//go:build unix

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const tripSource = `import { domain, concepts, concept, rules, rule, exposeHTTP, exposeMCP } from "@caja/domain"
import "./limits"
type Trip struct { days Number }
const isShort = fn(trip: Trip) -> Boolean { return trip.days < limits.most }
const travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules { rule(::isShort) }
}
`

// tripServer is a program under --watch that answers over HTTP.
type tripServer struct {
	*watched
	address string
}

func freeAddress(t *testing.T) (address, port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address = listener.Addr().String()
	_, port, _ = net.SplitHostPort(address)
	return address, port
}

func (s tripServer) ask() (string, error) {
	response, err := http.Post("http://"+s.address+"/verify/Trip", "application/json", strings.NewReader(`{"days":7}`))
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	return string(text), err
}

// waitFor asks until the answer starts like this. An empty one is for no server.
func (s tripServer) waitFor(want string) {
	s.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got, err := s.ask()
		if want == "" && errors.Is(err, syscall.ECONNREFUSED) || want != "" && strings.HasPrefix(got, want) {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("got %s (%v), want %s", got, err, want)
		}
	}
}

func (s tripServer) setMost(most string) {
	s.t.Helper()
	s.write("limits.caja", "const most = "+most+"\n")
}

// TestRunWatchHTTP changes a script that answers over HTTP.
func TestRunWatchHTTP(t *testing.T) {
	t.Parallel()
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	address, port := freeAddress(t)
	s := tripServer{startWatching(t, map[string]string{
		"main.caja":                            tripSource + "exposeHTTP(travel, port: " + port + ")\n",
		"limits.caja":                          "const most = 5\n",
		"node_modules/@caja/domain/index.caja": string(library),
	}, "run"), address}
	s.waitFor(`{"valid":false,`)
	s.setMost("10")
	s.waitFor(`{"valid":true,`)
	// No answer is better than one from rules that aren't there anymore.
	s.setMost("")
	s.expect("The server is stopped until this is fixed")
	s.waitFor("")
	s.setMost("6")
	s.waitFor(`{"valid":false,`)

	s.expect("limits.caja changed")
	s.stop(syscall.SIGINT)
}

// TestRunWatchBoth has a program that an agent asks, and others over HTTP. That
// goes on when the agent is gone.
func TestRunWatchBoth(t *testing.T) {
	t.Parallel()
	address, port := freeAddress(t)
	both := fmt.Sprintf("async exposeMCP(travel)\nexposeHTTP(travel, port: %s)\n", port)
	a := connect(t, false, map[string]string{"main.caja": tripSource + both, "limits.caja": "const most = 5\n"})
	s := tripServer{a.watched, address}
	const question = `{"name":"verify","arguments":{"name":"Trip","data":{"days":7}}}`
	s.waitFor(`{"valid":false,`)
	a.send(2, "tools/call", question)
	a.expect(2, "Not valid.")
	s.setMost("10")
	a.send(3, "tools/call", question)
	a.expectChanged()
	a.expect(3, "Valid.")
	s.waitFor(`{"valid":true,`)

	if err := a.input.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	s.waitFor(`{"valid":true,`)
	s.setMost("6")
	s.waitFor(`{"valid":false,`)
	s.setMost("")
	s.waitFor("")
	s.setMost("8")
	s.waitFor(`{"valid":true,`)
	// Without a server, nobody is left who could ask.
	s.write("main.caja", tripSource+"exposeMCP(travel)\n")
	done := make(chan error, 1)
	go func() { done <- a.command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("it ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("it goes on")
		_ = a.command.Process.Signal(syscall.SIGINT)
		<-done
	}
}
