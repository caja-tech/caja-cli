package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
)

// agentConnection is what --watch keeps open for an agent that speaks MCP on
// standard input and output, while the program behind it is replaced by others.
// It passes messages on, and only looks at which requests have no answer yet.
type agentConnection struct {
	// lines has what the agent sends. It is closed when the agent is gone.
	lines chan []byte

	mutex  sync.Mutex
	output io.Writer
	// open has the requests without an answer, first one first.
	open []request
	// hello and ready are the handshake of an older version of MCP. Each new
	// program needs them too.
	hello, ready []byte
}

type request struct {
	id string
	// line is the whole message. A few can have the same one.
	line   []byte
	isCall bool
}

// handshakeID marks the answer to a handshake that the agent didn't send.
const handshakeID = `"caja/handshake"`

// message has the parts of a message that matter here.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		RequestID json.RawMessage `json:"requestId"`
	} `json:"params"`
}

// readMessages returns the messages in a line, which can be several in one
// version of MCP. It returns none for anything else.
func readMessages(line []byte) []message {
	var one message
	if json.Unmarshal(line, &one) == nil {
		return []message{one}
	}
	var several []message
	if json.Unmarshal(line, &several) == nil {
		return several
	}
	return nil
}

// connectAgent starts to read what an agent sends.
func connectAgent(input io.Reader, output io.Writer) *agentConnection {
	c := &agentConnection{lines: make(chan []byte), output: output}
	go func() {
		defer close(c.lines)
		for reader := bufio.NewReader(input); ; {
			line, err := reader.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				c.lines <- append(bytes.TrimRight(line, "\r\n"), '\n')
			}
			if err != nil {
				return
			}
		}
	}()
	return c
}

// note remembers what a line from the agent asks for.
func (c *agentConnection) note(line []byte) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	for _, m := range readMessages(line) {
		switch {
		case m.Method == "notifications/cancelled":
			c.close(string(m.Params.RequestID))
		case m.Method == "notifications/initialized":
			c.ready = line
		case m.Method != "" && m.ID != nil:
			if m.Method == "initialize" {
				c.hello, c.ready = line, nil
			}
			c.open = append(c.open, request{string(m.ID), line, m.Method == "tools/call"})
		}
	}
}

// close removes a request, and returns whether it was open.
func (c *agentConnection) close(id string) bool {
	i := slices.IndexFunc(c.open, func(r request) bool { return r.id == id })
	if i < 0 {
		return false
	}
	c.open = slices.Delete(c.open, i, i+1)
	return true
}

// answer passes a line of a program on to the agent. It leaves out answers that
// the agent doesn't wait for: to the handshake for a new program, and to what
// it has cancelled.
func (c *agentConnection) answer(line []byte) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	isWanted := false
	for _, m := range readMessages(line) {
		if m.Method != "" || m.ID == nil || string(m.ID) == "null" {
			isWanted = true
		} else if c.close(string(m.ID)) {
			isWanted = true
		}
	}
	if isWanted {
		_, _ = c.output.Write(line)
	}
}

func (c *agentConnection) openCount() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return len(c.open)
}

// refuseCalls answers every open call with an error, before a program that would
// repeat them otherwise. They may have done something already.
func (c *agentConnection) refuseCalls(reason string) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	text, _ := json.Marshal(reason)
	c.open = slices.DeleteFunc(c.open, func(r request) bool {
		if r.isCall {
			_, _ = fmt.Fprintf(c.output, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":%s}}`+"\n", r.id, text)
		}
		return r.isCall
	})
}

// introduction returns what a new program has to read first: the handshake, and
// then what the one before it didn't answer.
func (c *agentConnection) introduction() []byte {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	var lines [][]byte
	isPending := slices.ContainsFunc(c.open, func(r request) bool { return bytes.Equal(r.line, c.hello) })
	if c.hello != nil && !isPending {
		var hello map[string]json.RawMessage
		if json.Unmarshal(c.hello, &hello) == nil {
			hello["id"] = json.RawMessage(handshakeID)
			line, _ := json.Marshal(hello)
			lines = append(lines, append(line, '\n'))
		}
	}
	for _, r := range c.open {
		// A line with several requests is there once for each.
		if !slices.ContainsFunc(lines, func(line []byte) bool { return bytes.Equal(line, r.line) }) {
			lines = append(lines, r.line)
		}
	}
	if c.ready != nil {
		lines = append(lines, c.ready)
	}
	return bytes.Join(lines, nil)
}

// announce tells an agent with a handshake to read the list of tools again.
// Without one, it knows that it can't keep the list.
func (c *agentConnection) announce() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.ready != nil {
		_, _ = io.WriteString(c.output, `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`+"\n")
	}
}

// agentOutput is the standard output of a program for the agent.
type agentOutput struct {
	*agentConnection
	rest []byte
}

func (o *agentOutput) Write(text []byte) (int, error) {
	o.rest = append(o.rest, text...)
	for {
		end := bytes.IndexByte(o.rest, '\n')
		if end < 0 {
			return len(text), nil
		}
		o.answer(o.rest[:end+1])
		o.rest = o.rest[end+1:]
	}
}

// agentInput is the standard input of a program for an agent. Writing to it
// doesn't wait until the program reads.
type agentInput struct {
	file    *os.File
	mutex   sync.Mutex
	changed *sync.Cond
	waiting []byte
	isEnded bool
}

// newAgentInput returns the end for the program too.
func newAgentInput() (*agentInput, *os.File, error) {
	reading, writing, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	i := &agentInput{file: writing}
	i.changed = sync.NewCond(&i.mutex)
	go i.pass()
	return i, reading, nil
}

func (i *agentInput) pass() {
	defer i.file.Close()
	for {
		i.mutex.Lock()
		for len(i.waiting) == 0 && !i.isEnded {
			i.changed.Wait()
		}
		next := i.waiting
		i.waiting = nil
		i.mutex.Unlock()
		if len(next) == 0 {
			return
		}
		if _, err := i.file.Write(next); err != nil {
			return // the program has ended
		}
	}
}

func (i *agentInput) send(text []byte) {
	i.mutex.Lock()
	defer i.mutex.Unlock()
	i.waiting = append(i.waiting, text...)
	i.changed.Signal()
}

// end closes the input once everything is written.
func (i *agentInput) end() {
	i.mutex.Lock()
	defer i.mutex.Unlock()
	i.isEnded = true
	i.changed.Signal()
}
