package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"caja-cli/internal/file"
	"caja-cli/internal/ilruntime"
)

// serverProgram has a route that does next to nothing, and one that computes
// for a while.
const serverProgram = `import "http"
let router = http.newRouter()
let sum = fn(n: Number, total: Number) -> Number {
	if (n == 0) { return total }
	return sum(n - 1, total + n % 7)
}
router.get("/light", fn(req: http.Request) -> http.Response { return http.ok("hello") })
router.get("/heavy", fn(req: http.Request) -> http.Response { return http.ok("${sum(20000, 0)}") })
http.listen(router, 1)
`

const (
	clients    = 32
	serverTime = 2 * time.Second
)

// measureServer prints how many requests per second a server answers, with
// more and more threads. The clients run on the same machine, and take their
// part of it.
func measureServer(rt, folder string) error {
	path := filepath.Join(folder, "server"+file.EXTENSION)
	if err := os.WriteFile(path, []byte(serverProgram), 0644); err != nil {
		return err
	}
	compiled, err := compile(path, folder)
	if err != nil {
		return err
	}
	first := map[string]float64{}
	for threads := 1; threads <= runtime.NumCPU(); threads *= 2 {
		for _, route := range []string{"light", "heavy"} {
			rate, err := requestRate(rt, compiled.path, route, threads)
			if err != nil {
				return err
			}
			if threads == 1 {
				first[route] = rate
			}
			fmt.Printf("%-6s %3d threads %10.0f requests/s  %5.1fx\n", route, threads, rate, rate/first[route])
		}
	}
	return nil
}

func requestRate(rt, path, route string, threads int) (float64, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	command := exec.Command(rt, path)
	command.Stderr = os.Stderr
	command.Env = append(os.Environ(),
		fmt.Sprintf("%s=%d", ilruntime.PortVariable, port), fmt.Sprintf("CAJA_THREADS=%d", threads))
	if err := command.Start(); err != nil {
		return 0, err
	}
	defer func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	}()

	url := fmt.Sprintf("http://127.0.0.1:%d/%s", port, route)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: clients}}
	ask := func() error {
		response, err := client.Get(url)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		_, err = io.Copy(io.Discard, response.Body)
		if err == nil && response.StatusCode != http.StatusOK {
			err = fmt.Errorf("%s: %s", url, response.Status)
		}
		return err
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err = ask(); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return 0, err
		}
	}

	var count atomic.Int64
	var group sync.WaitGroup
	failures := make(chan error, clients)
	begin := time.Now()
	for range clients {
		group.Go(func() {
			for time.Since(begin) < serverTime {
				if err := ask(); err != nil {
					failures <- err
					return
				}
				count.Add(1)
			}
		})
	}
	group.Wait()
	select {
	case err := <-failures:
		return 0, err
	default:
		return float64(count.Load()) / time.Since(begin).Seconds(), nil
	}
}
