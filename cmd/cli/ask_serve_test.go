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
)

const tripSource = `import { domain, concepts, concept, rules, rule } from "@caja/domain"
import "./limits"
type Trip struct { days Number }
const isShort = fn(trip: Trip) -> Boolean { return trip.days < limits.most }
const travel = domain("Travel") {
	concepts { concept(::Trip) }
	rules { rule(::isShort) }
}
`

// TestAskServe changes a script while a server answers questions about it.
func TestAskServe(t *testing.T) {
	t.Parallel()
	library, err := os.ReadFile(filepath.Join("..", "..", "domain", "index.caja"))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	_, port, _ := net.SplitHostPort(address)
	question := []string{"serve", "--port", port}
	w := watchQuestion(t, map[string]string{
		"main.caja":                            tripSource,
		"limits.caja":                          "const most = 5\n",
		"node_modules/@caja/domain/index.caja": string(library),
	}, question, "ask")
	w.expect("Listening on http://" + address + "\n")
	// verify asks right after a change, and expects no old answer.
	verify := func(status int, want string) {
		t.Helper()
		response, err := http.Post("http://"+address+"/verify/Trip", "application/json", strings.NewReader(`{"days":7}`))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		got, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status || !strings.HasPrefix(string(got), want) {
			t.Errorf("got %d and %s (%v), want %d and %s", response.StatusCode, got, err, status, want)
		}
	}
	for _, most := range []int{5, 10, 6, 8} {
		w.write("limits.caja", fmt.Sprintf("const most = %d\n", most))
		// Each thread has to notice it.
		for range 20 {
			verify(200, fmt.Sprintf(`{"valid":%t,`, most > 7))
		}
	}
	w.write("limits.caja", "const most = \n")
	verify(500, `{"error":"nothing can be asked until this is fixed: errors found while`)
	w.write("limits.caja", "const most = 9\n")
	verify(200, `{"valid":true,`)

	if err := w.command.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if err := w.command.Wait(); err != nil {
		t.Errorf("it ended with %v", err)
	}
	if err := syscall.Kill(-w.command.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("a process is left behind: %v", err)
	}
}
