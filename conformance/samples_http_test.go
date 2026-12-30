package conformance

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime/runtimetest"
)

// httpSampleHardcodedAddr is the port samples/http/http.caja passes to
// http.listen in its own source. Nothing binds it any more — every test
// below starts its sample on a reserved free port — but
// TestHTTPSampleCajaHTTPPortEnvOverridesPort still needs the literal, to
// assert the override really moved the server OFF it.
const httpSampleHardcodedAddr = "127.0.0.1:8089"

// startHTTPSampleOnFreePort starts a sample on a port reserved for this run
// and returns the address it is actually listening on.
//
// It works because CAJA_HTTP_PORT overrides whatever port literal the .caja
// source passed to http.listen — the
// same mechanism `caja listen --port` uses, and the same approach
// cmd/cli's build_test.go/serve_test.go already take. So the samples keep
// their readable hardcoded ports and the tests stop depending on them.
func startHTTPSampleOnFreePort(t *testing.T, sampleDir string, extraEnv ...string) (string, *exec.Cmd, *bytes.Buffer) {
	t.Helper()
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	env := append([]string{fmt.Sprintf("CAJA_HTTP_PORT=%d", port)}, extraEnv...)
	cmd, stderr := startHTTPSample(t, sampleDir, addr, env...)
	return addr, cmd, stderr
}

// startHTTPSample runs a sample until the caller stops it, and returns once it
// accepts connections on addr. It runs in the folder of the sample, since a
// sample may serve files from there.
func startHTTPSample(t *testing.T, name string, addr string, extraEnv ...string) (cmd *exec.Cmd, stderr *bytes.Buffer) {
	t.Helper()
	source, err := os.ReadFile(samplePath(name))
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(runtimetest.Build(t), compile(t, t.TempDir(), string(source)))
	cmd.Dir = filepath.Join(samplesDir, name)
	stderr = &bytes.Buffer{}
	cmd.Stderr = stderr
	cmd.Env = append(os.Environ(), extraEnv...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, dialErr := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if dialErr == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server never accepted connections on %s within timeout; stderr:\n%s", addr, stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	return cmd, stderr
}

// TestHTTPSampleServesRequests is the end-to-end check for the http builtin
// module: starts samples/http/http.caja as a live server and exercises
// routing, path params, JSON responses, and middleware-based auth over real
// HTTP against it.
func TestHTTPSampleServesRequests(t *testing.T) {
	addr, cmd, _ := startHTTPSampleOnFreePort(t, "http")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	get := func(path string, headers map[string]string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatalf("failed to build request for %s: %v", path, err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request to %s failed: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("failed to read response body from %s: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	if status, body := get("/hello", nil); status != 200 || body != "Hello, world!" {
		t.Errorf("GET /hello: expected 200 %q, got %d %q", "Hello, world!", status, body)
	}

	if status, body := get("/users/42", nil); status != 200 || !strings.Contains(body, `"id":"42"`) {
		t.Errorf(`GET /users/42: expected 200 with "id":"42" in body, got %d %q`, status, body)
	}

	if status, _ := get("/admin", nil); status != 401 {
		t.Errorf("GET /admin without Authorization: expected 401, got %d", status)
	}

	if status, body := get("/admin", map[string]string{"Authorization": "x"}); status != 200 || body != "welcome, admin" {
		t.Errorf("GET /admin with Authorization: expected 200 %q, got %d %q", "welcome, admin", status, body)
	}

	postJSON := func(path string, jsonBody string) (int, string) {
		resp, err := http.Post("http://"+addr+path, "application/json", strings.NewReader(jsonBody))
		if err != nil {
			t.Fatalf("request to %s failed: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("failed to read response body from %s: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	if status, body := postJSON("/echo", `{"name": "abner"}`); status != 200 || !strings.Contains(body, `"name":"abner"`) {
		t.Errorf(`POST /echo: expected 200 with "name":"abner" in body, got %d %q`, status, body)
	}

	// The status code and body that notFound, badRequest and serverError
	// produce.
	if status, body := get("/missing", nil); status != 404 || body != "nothing here" {
		t.Errorf(`GET /missing: expected 404 %q, got %d %q`, "nothing here", status, body)
	}

	if status, body := get("/bad", nil); status != 400 || body != "bad input" {
		t.Errorf(`GET /bad: expected 400 %q, got %d %q`, "bad input", status, body)
	}

	if status, body := get("/boom", nil); status != 500 || body != "kaboom" {
		t.Errorf(`GET /boom: expected 500 %q, got %d %q`, "kaboom", status, body)
	}

	// /echo returns a response made with http.json, which must have the
	// Content-Type of JSON and not just a body that looks like it.
	echoResp, err := http.Post("http://"+addr+"/echo", "application/json", strings.NewReader(`{"name": "abner"}`))
	if err != nil {
		t.Fatalf("request to /echo failed: %v", err)
	}
	echoResp.Body.Close()
	if ct := echoResp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf(`POST /echo: expected Content-Type "application/json", got %q`, ct)
	}

	// /custom builds its response by directly constructing an http.Response
	// struct literal (status/headers/body fields set by hand) rather than
	// going through http.ok/text/json -- a legal, previously-unexercised
	// construction path (http.Response is just a regular module-exported
	// struct type, so `http.Response{...}` parses and type-checks the same
	// as any other qualified struct literal -- see
	// analyzer/find.go's dotted-name lookup and
	// parser.go's parseStructLiteral property-expression case). This confirms
	// that path produces a real, correctly-shaped HTTP response end to end,
	// including a header set by hand through the struct literal's `headers`
	// field rather than one of the builtin response constructors.
	customResp, err := http.Get("http://" + addr + "/custom")
	if err != nil {
		t.Fatalf("request to /custom failed: %v", err)
	}
	defer customResp.Body.Close()
	customBody, err := io.ReadAll(customResp.Body)
	if err != nil {
		t.Fatalf("failed to read /custom response body: %v", err)
	}
	if customResp.StatusCode != 201 || string(customBody) != "custom" {
		t.Errorf(`GET /custom: expected 201 "custom", got %d %q`, customResp.StatusCode, string(customBody))
	}
	if got := customResp.Header.Get("X-Custom"); got != "yes" {
		t.Errorf(`GET /custom: expected header X-Custom: "yes", got %q`, got)
	}
}

// TestHTTPSampleGracefulShutdown checks that a server stops cleanly on
// SIGTERM, with exit status 0, which gives requests in progress a chance to
// finish.
func TestHTTPSampleGracefulShutdown(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http")

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("failed to send SIGTERM: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("expected a clean exit after SIGTERM, got: %v; stderr:\n%s", err, stderr.String())
		}
	// A server waits at most 10s for requests in progress; the rest is slack.
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("server did not exit within the shutdown timeout after SIGTERM; stderr:\n%s", stderr.String())
	}

	// The server must actually have stopped accepting connections, not just
	// exited for an unrelated reason.
	if _, dialErr := net.DialTimeout("tcp", addr, 200*time.Millisecond); dialErr == nil {
		t.Errorf("expected %s to stop accepting connections after shutdown, but it's still listening", addr)
	}
}

// TestHTTPSampleCajaHTTPPortEnvOverridesPort confirms http.listen
// honors CAJA_HTTP_PORT over the port literal the .caja source
// itself passed to http.listen(...) — the mechanism `caja listen`'s --port
// flag relies on (cmd/cli/listen.go sets this exact env var before running
// the script). samples/http/http.caja hardcodes port 8089; starting it with
// CAJA_HTTP_PORT set to a different port must make it listen there instead,
// and NOT still be reachable on its hardcoded port.
func TestHTTPSampleCajaHTTPPortEnvOverridesPort(t *testing.T) {
	overriddenAddr, cmd, _ := startHTTPSampleOnFreePort(t, "http")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Get("http://" + overriddenAddr + "/hello")
	if err != nil {
		t.Fatalf("request to overridden port failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("expected 200 from the overridden port, got %d", resp.StatusCode)
	}

	if _, dialErr := net.DialTimeout("tcp", httpSampleHardcodedAddr, 200*time.Millisecond); dialErr == nil {
		t.Errorf("expected the server to NOT be listening on its hardcoded port %s once CAJA_HTTP_PORT overrides it", httpSampleHardcodedAddr)
	}
}

// TestHTTPSampleTrustProxyControlsIPHeaderTrust confirms req.ip ignores
// X-Forwarded-For/X-Real-IP by default (any direct client could otherwise
// spoof its IP and dodge an IP-keyed rate limiter) and only honors them once
// CAJA_TRUST_PROXY is explicitly set, in this order: X-Forwarded-For's first
// entry, then X-Real-IP, then the raw TCP peer address.
func TestHTTPSampleTrustProxyControlsIPHeaderTrust(t *testing.T) {
	whoami := func(addr string, headers map[string]string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/whoami", nil)
		if err != nil {
			t.Fatalf("failed to build request: %v", err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}

	t.Run("untrusted by default", func(t *testing.T) {
		addr, cmd, _ := startHTTPSampleOnFreePort(t, "http")
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		ip := whoami(addr, map[string]string{"X-Forwarded-For": "203.0.113.5"})
		if ip != "127.0.0.1" {
			t.Errorf("expected the spoofed X-Forwarded-For to be ignored and req.ip to be the real peer 127.0.0.1, got %q", ip)
		}
	})

	t.Run("trusted once CAJA_TRUST_PROXY is set", func(t *testing.T) {
		addr, cmd, _ := startHTTPSampleOnFreePort(t, "http", "CAJA_TRUST_PROXY=1")
		defer func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}()

		if ip := whoami(addr, map[string]string{"X-Forwarded-For": "203.0.113.5, 10.0.0.1"}); ip != "203.0.113.5" {
			t.Errorf("expected req.ip to be the first X-Forwarded-For entry 203.0.113.5, got %q", ip)
		}
		if ip := whoami(addr, map[string]string{"X-Real-IP": "198.51.100.7"}); ip != "198.51.100.7" {
			t.Errorf("expected req.ip to fall back to X-Real-IP 198.51.100.7 when X-Forwarded-For is absent, got %q", ip)
		}
		if ip := whoami(addr, nil); ip != "127.0.0.1" {
			t.Errorf("expected req.ip to fall back to the real peer 127.0.0.1 when neither header is present, got %q", ip)
		}
	})
}

// TestHTTPRateLimitSampleEnforcesLimit pins both halves of the token-bucket
// contract: the first `burst` requests succeed, the next is rejected with
// 429, and after waiting long enough for the bucket to refill at the
// configured rate, a subsequent request succeeds again. Timing margins are
// generous (1.1s for a 2 req/s rate, i.e. margin for >2 tokens) to avoid CI
// flakiness.
func TestHTTPRateLimitSampleEnforcesLimit(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_rate_limit")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	get := func() int {
		resp, err := http.Get("http://" + addr + "/limited")
		if err != nil {
			t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	for i := 0; i < 2; i++ {
		if status := get(); status != 200 {
			t.Errorf("request %d: expected 200 within burst, got %d", i+1, status)
		}
	}

	if status := get(); status != 429 {
		t.Errorf("request beyond burst: expected 429, got %d", status)
	}

	time.Sleep(1100 * time.Millisecond)

	if status := get(); status != 200 {
		t.Errorf("request after refill wait: expected 200, got %d", status)
	}
}

// TestHTTPRateLimitSampleSetsRateLimitHeaders confirms X-RateLimit-Limit/
// Remaining/Reset are set on every response from a rate-limited route
// (allowed or not, so a well-behaved client can see its quota before ever
// hitting the limit), and that Retry-After is set specifically on the 429 --
// the one of the four with defined meaning outside a rate-limit context
// (RFC 7231). samples/http_rate_limit configures rps=2, burst=2.
func TestHTTPRateLimitSampleSetsRateLimitHeaders(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_rate_limit")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	get := func() *http.Response {
		resp, err := http.Get("http://" + addr + "/limited")
		if err != nil {
			t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}

	first := get()
	if first.StatusCode != 200 {
		t.Fatalf("expected first request to be allowed (within burst), got %d", first.StatusCode)
	}
	if got := first.Header.Get("X-RateLimit-Limit"); got != "2" {
		t.Errorf("first request: expected X-RateLimit-Limit 2, got %q", got)
	}
	if got := first.Header.Get("X-RateLimit-Remaining"); got != "1" {
		t.Errorf("first request: expected X-RateLimit-Remaining 1 (2 burst minus this request), got %q", got)
	}
	if got := first.Header.Get("X-RateLimit-Reset"); got == "" {
		t.Errorf("first request: expected a non-empty X-RateLimit-Reset, got none")
	}
	if got := first.Header.Get("Retry-After"); got != "" {
		t.Errorf("first request: expected no Retry-After on an allowed request, got %q", got)
	}

	second := get()
	if got := second.Header.Get("X-RateLimit-Remaining"); got != "0" {
		t.Errorf("second request: expected X-RateLimit-Remaining 0 (burst exhausted), got %q", got)
	}

	rejected := get()
	if rejected.StatusCode != 429 {
		t.Fatalf("expected the third request beyond burst to be rejected, got %d", rejected.StatusCode)
	}
	if got := rejected.Header.Get("Retry-After"); got == "" {
		t.Errorf("expected a non-empty Retry-After on the 429 response, got none")
	}
	if got := rejected.Header.Get("X-RateLimit-Remaining"); got != "0" {
		t.Errorf("rejected request: expected X-RateLimit-Remaining 0, got %q", got)
	}
}

// TestHTTPRateLimitSamplePreservesHandlerSetHeaders checks that
// http.rateLimiter adds its headers without losing the ones that the handler
// has set. The /limited-custom-headers route of samples/http_rate_limit
// returns an http.Response struct literal with an X-Custom header.
func TestHTTPRateLimitSamplePreservesHandlerSetHeaders(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_rate_limit")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Get("http://" + addr + "/limited-custom-headers")
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	if resp.StatusCode != 201 {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Custom"); got != "yes" {
		t.Errorf("expected the handler-set X-Custom header to survive the limiter, got %q", got)
	}
	if got := resp.Header.Get("X-RateLimit-Limit"); got != "2" {
		t.Errorf("expected X-RateLimit-Limit 2 alongside the handler-set header, got %q", got)
	}
	if got := resp.Header.Get("X-RateLimit-Remaining"); got == "" {
		t.Errorf("expected a non-empty X-RateLimit-Remaining alongside the handler-set header, got none")
	}
}

// TestHTTPConcurrencyLimitSampleCapsInFlightRequests is the end-to-end check
// for http.concurrencyLimiter: fires several requests at a handler that's
// deliberately slow (samples/http_concurrency_limit's /slow sleeps) at once, and confirms the limiter caps how many run concurrently rather than
// how many run per second. Assertions use safe bounds (never more than the
// configured max succeed; at least one is rejected) rather than an exact
// split, since precise timing isn't guaranteed even
// though the 500ms window makes overlap highly reliable in
// practice. A final request after the batch completes confirms slots are
// released (not leaked) once their handler returns.
func TestHTTPConcurrencyLimitSampleCapsInFlightRequests(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_concurrency_limit")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	const batchSize = 5
	const maxConcurrent = 2

	var wg sync.WaitGroup
	var mu sync.Mutex
	var successCount, rejectedCount int
	wg.Add(batchSize)
	for i := 0; i < batchSize; i++ {
		go func() {
			defer wg.Done()
			resp, err := http.Get("http://" + addr + "/slow")
			if err != nil {
				t.Errorf("request failed: %v; stderr:\n%s", err, stderr.String())
				return
			}
			defer resp.Body.Close()
			io.Copy(io.Discard, resp.Body)
			mu.Lock()
			defer mu.Unlock()
			switch resp.StatusCode {
			case 200:
				successCount++
			case 429:
				rejectedCount++
			default:
				t.Errorf("unexpected status %d from a batch request", resp.StatusCode)
			}
		}()
	}
	wg.Wait()

	if successCount > maxConcurrent {
		t.Errorf("expected at most %d concurrent successes, got %d", maxConcurrent, successCount)
	}
	if successCount < 1 {
		t.Errorf("expected at least 1 request to succeed within the concurrency limit, got %d", successCount)
	}
	if rejectedCount < 1 {
		t.Errorf("expected at least 1 request to be rejected once the concurrency limit was exceeded, got %d rejected (successCount=%d)", rejectedCount, successCount)
	}

	// The batch's handlers have all returned by the time wg.Wait() unblocks,
	// so every slot should be released -- a fresh request must succeed.
	final, err := http.Get("http://" + addr + "/slow")
	if err != nil {
		t.Fatalf("final request failed: %v; stderr:\n%s", err, stderr.String())
	}
	defer final.Body.Close()
	io.Copy(io.Discard, final.Body)
	if final.StatusCode != 200 {
		t.Errorf("expected a request after the batch completed to succeed (slots released, not leaked), got %d", final.StatusCode)
	}
}

// TestHTTPConcurrencyLimitSamplePreservesHandlerSetHeaders is the counterpart
// of TestHTTPRateLimitSamplePreservesHandlerSetHeaders for
// http.concurrencyLimiter.
func TestHTTPConcurrencyLimitSamplePreservesHandlerSetHeaders(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_concurrency_limit")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Get("http://" + addr + "/custom-headers")
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	if resp.StatusCode != 201 {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Custom"); got != "yes" {
		t.Errorf("expected the handler-set X-Custom header to survive the limiter, got %q", got)
	}
	if got := resp.Header.Get("X-Concurrency-Limit"); got != "2" {
		t.Errorf("expected X-Concurrency-Limit 2 alongside the handler-set header, got %q", got)
	}
	if got := resp.Header.Get("X-Concurrency-Remaining"); got == "" {
		t.Errorf("expected a non-empty X-Concurrency-Remaining alongside the handler-set header, got none")
	}
}

// startFakeRedisServer starts a minimal TCP server understanding just enough
// RESP framing to consume one EVAL command per call (without interpreting
// its contents) and reply with the next entry in scriptedReplies, in order.
// This repo has no CI test infrastructure at all (no go test workflow, no
// service containers, no docker-compose) and no real Redis is available in
// this environment either, so this is how the distributed rate limiter's
// actual enforcement path gets tested deterministically instead of only its
// fail-open path.
func startFakeRedisServer(t *testing.T, scriptedReplies []string) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start fake redis listener: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	var mu sync.Mutex
	next := 0
	handle := func(conn net.Conn) {
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			if err := fakeRedisReadEvalCommand(r); err != nil {
				return
			}
			mu.Lock()
			idx := next
			next++
			mu.Unlock()
			if idx >= len(scriptedReplies) {
				return
			}
			if _, err := conn.Write([]byte(scriptedReplies[idx])); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(conn)
		}
	}()
	return ln.Addr().String()
}

// fakeRedisReadEvalCommand consumes exactly one RESP array-of-bulk-strings
// command from r without interpreting its contents, just enough to frame
// successive commands correctly on a reused pooled connection.
func fakeRedisReadEvalCommand(r *bufio.Reader) error {
	line, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) == 0 || line[0] != '*' {
		return fmt.Errorf("expected array header, got %q", line)
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil {
		return err
	}
	for i := 0; i < n; i++ {
		head, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		head = strings.TrimRight(head, "\r\n")
		if len(head) == 0 || head[0] != '$' {
			return fmt.Errorf("expected bulk string header, got %q", head)
		}
		size, err := strconv.Atoi(head[1:])
		if err != nil {
			return err
		}
		buf := make([]byte, size+2) // +2 consumes the trailing \r\n
		if _, err := io.ReadFull(r, buf); err != nil {
			return err
		}
	}
	return nil
}

// TestHTTPDistributedRateLimitSampleEnforcesLimitAndSetsHeaders drives the
// actual enforcement path (not just fail-open) against a fake Redis server
// scripted to return specific counts, confirming the limiter correctly
// allows/rejects based on the count and fills in X-RateLimit-*/Retry-After
// from the scripted TTL. samples/http_distributed_rate_limit configures
// maxRequests=3.
func TestHTTPDistributedRateLimitSampleEnforcesLimitAndSetsHeaders(t *testing.T) {
	redisAddr := startFakeRedisServer(t, []string{
		"*2\r\n:1\r\n:60\r\n", // count=1, ttl=60 -> allowed (limit is 3)
		"*2\r\n:4\r\n:37\r\n", // count=4 > limit 3, ttl=37 -> rejected
	})

	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_distributed_rate_limit", "CAJA_REDIS_ADDR="+redisAddr)
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	get := func() *http.Response {
		resp, err := http.Get("http://" + addr + "/limited")
		if err != nil {
			t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
		}
		return resp
	}

	resp1 := get()
	defer resp1.Body.Close()
	if resp1.StatusCode != 200 {
		t.Errorf("expected 200 for count=1 within limit, got %d", resp1.StatusCode)
	}
	if got := resp1.Header.Get("X-RateLimit-Remaining"); got != "2" {
		t.Errorf("expected X-RateLimit-Remaining 2 (limit 3 - count 1), got %q", got)
	}

	resp2 := get()
	defer resp2.Body.Close()
	if resp2.StatusCode != 429 {
		t.Errorf("expected 429 for count=4 over limit 3, got %d", resp2.StatusCode)
	}
	if got := resp2.Header.Get("Retry-After"); got != "37" {
		t.Errorf("expected Retry-After 37 from the fake server's scripted ttl, got %q", got)
	}
}

// TestHTTPDistributedRateLimitSampleFailsOpenWhenRedisUnreachable confirms a
// request still succeeds -- and resolves quickly, not just eventually --
// when CAJA_REDIS_ADDR points at a port nothing is listening on, and that no
// X-RateLimit-* headers are set on a fail-open response (there's no real
// limiter data to report).
func TestHTTPDistributedRateLimitSampleFailsOpenWhenRedisUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve an address: %v", err)
	}
	unreachableAddr := ln.Addr().String()
	ln.Close() // guaranteed nothing is listening here now

	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_distributed_rate_limit", "CAJA_REDIS_ADDR="+unreachableAddr)
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	start := time.Now()
	resp, err := http.Get("http://" + addr + "/limited")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("expected fail-open to allow the request (200), got %d", resp.StatusCode)
	}
	if elapsed > 500*time.Millisecond {
		t.Errorf("expected fail-open to resolve well under a second (200ms dial timeout), took %v", elapsed)
	}
	if got := resp.Header.Get("X-RateLimit-Limit"); got != "" {
		t.Errorf("expected no X-RateLimit-* headers on a fail-open response, got %q", got)
	}
}

// TestHTTPDistributedRateLimitSampleFailsOpenWhenRedisAddrUnset confirms
// "not configured" (CAJA_REDIS_ADDR unset entirely) shares the exact same
// fail-open path as "configured but unreachable" -- no special-casing.
func TestHTTPDistributedRateLimitSampleFailsOpenWhenRedisAddrUnset(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_distributed_rate_limit")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Get("http://" + addr + "/limited")
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("expected fail-open to allow the request when CAJA_REDIS_ADDR is unset, got %d", resp.StatusCode)
	}
}

// TestHTTPJSONSampleParsesRequestBodies is the end-to-end check for
// http.parseJSON, including objects and arrays inside others, where the value
// that is indexed has the type Any.
func TestHTTPJSONSampleParsesRequestBodies(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_json")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	postJSON := func(path string, jsonBody string) (int, string) {
		resp, err := http.Post("http://"+addr+path, "application/json", strings.NewReader(jsonBody))
		if err != nil {
			t.Fatalf("request to %s failed: %v; stderr:\n%s", path, err, stderr.String())
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("failed to read response body from %s: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	// Flat fields of different types, all read with cast.to.
	if status, body := postJSON("/users", `{"name":"abner","age":30,"active":true}`); status != 200 ||
		!strings.Contains(body, `"name":"abner"`) || !strings.Contains(body, `"age":30`) || !strings.Contains(body, `"isActive":true`) {
		t.Errorf("POST /users: expected 200 with name/age/isActive echoed back, got %d %q", status, body)
	}

	// A field one level deep: parsed["address"]["city"].
	if status, body := postJSON("/nested", `{"address":{"city":"Lisbon"}}`); status != 200 || !strings.Contains(body, `"city":"Lisbon"`) {
		t.Errorf(`POST /nested: expected 200 with "city":"Lisbon", got %d %q`, status, body)
	}

	// An element of a nested array: parsed["tags"][0].
	if status, body := postJSON("/tags", `{"tags":["go","caja"]}`); status != 200 || !strings.Contains(body, `"first":"go"`) {
		t.Errorf(`POST /tags: expected 200 with "first":"go", got %d %q`, status, body)
	}

	// A malformed body stops the handler with an error, which must become a
	// 500 and not end the server. The next request proves that the server is
	// still there.
	if status, _ := postJSON("/users", `not valid json`); status != 500 {
		t.Errorf("POST /users with a malformed body: expected 500, got %d", status)
	}

	if status, body := postJSON("/users", `{"name":"still-alive","age":1,"active":false}`); status != 200 || !strings.Contains(body, `"name":"still-alive"`) {
		t.Errorf("POST /users after a prior malformed request: expected the server to still be up and serving 200s, got %d %q", status, body)
	}
}

// TestHTTPTimeoutsSampleClosesSlowClientConnection is a slowloris-style check:
// a server must drop a client that sends part of a request line and then goes
// silent, after about 5 seconds. A Caja program can't act as a slow client, so
// the test uses a raw socket.
func TestHTTPTimeoutsSampleClosesSlowClientConnection(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_timeouts")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	// A normal fast request must still work fine with the timeouts in place.
	resp, err := http.Get("http://" + addr + "/ping")
	if err != nil {
		t.Fatalf("GET /ping failed: %v; stderr:\n%s", err, stderr.String())
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "pong" {
		t.Errorf(`GET /ping: expected 200 "pong", got %d %q`, resp.StatusCode, string(body))
	}

	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("failed to dial %s: %v", addr, err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("GET /ping HTTP/1.1\r\n")); err != nil {
		t.Fatalf("failed to write partial request: %v", err)
	}

	// 9s is well over the server's 5s. If this deadline comes first, the
	// server never closed the connection on its own.
	_ = conn.SetReadDeadline(time.Now().Add(9 * time.Second))
	buf := make([]byte, 64)
	start := time.Now()
	n, readErr := conn.Read(buf)
	elapsed := time.Since(start)

	if netErr, ok := readErr.(net.Error); ok && netErr.Timeout() {
		t.Fatalf("server never closed the stalled connection within the test's own 9s deadline; stderr:\n%s", stderr.String())
	}
	if readErr == nil {
		t.Fatalf("expected the server to close the stalled connection, got %d bytes: %q; stderr:\n%s", n, buf[:n], stderr.String())
	}
	if elapsed < 3*time.Second {
		t.Errorf("expected the connection to stay open for roughly the 5s header timeout before the server closed it, closed after only %v", elapsed)
	}
}

// TestHTTPRoutingSampleMultiValueAndWildcards is the end-to-end check for
// Request.queryAll/headersAll (multi-value query params/headers, alongside
// the existing first-value-wins query/headers) and for ":name*" wildcard
// route segments. The
// /files/exact + /files/:path* pair checks that a literal route goes
// before a wildcard.
func TestHTTPRoutingSampleMultiValueAndWildcards(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_routing")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	get := func(path string, headers map[string]string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if err != nil {
			t.Fatalf("failed to build request for %s: %v", path, err)
		}
		for k, v := range headers {
			req.Header.Add(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request to %s failed: %v; stderr:\n%s", path, err, stderr.String())
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("failed to read response body from %s: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	if status, body := get("/tags?tag=a&tag=b", nil); status != 200 || !strings.Contains(body, `"tags":["a","b"]`) {
		t.Errorf(`GET /tags?tag=a&tag=b: expected 200 with "tags":["a","b"], got %d %q`, status, body)
	}

	// http.Header.Add (not Set) is required to actually send the same header
	// key twice -- Set would overwrite the first value.
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/header-values", nil)
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Add("X-Tag", "one")
	req.Header.Add("X-Tag", "two")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request to /header-values failed: %v; stderr:\n%s", err, stderr.String())
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"values":["one","two"]`) {
		t.Errorf(`GET /header-values: expected 200 with "values":["one","two"], got %d %q`, resp.StatusCode, string(body))
	}

	if status, body := get("/files/exact", nil); status != 200 || body != "exact match" {
		t.Errorf(`GET /files/exact: expected 200 "exact match" (literal route, not the wildcard), got %d %q`, status, body)
	}

	if status, body := get("/files/a/b/c", nil); status != 200 || body != "a/b/c" {
		t.Errorf(`GET /files/a/b/c: expected 200 "a/b/c" (wildcard capturing the rest of the path), got %d %q`, status, body)
	}
}

// TestHTTPStaticSampleServesFiles is the end-to-end check for router.static:
// directory-index defaulting at the mount root, an explicit file, a nested
// asset (proving the mount serves subdirectories, not just its top level),
// a 404 for a missing file within the mount, and a literal API route
// registered on the same router still working alongside the static mount.
func TestHTTPStaticSampleServesFiles(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_static")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	get := func(path string) (int, string) {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			t.Fatalf("request to %s failed: %v; stderr:\n%s", path, err, stderr.String())
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("failed to read response body from %s: %v", path, err)
		}
		return resp.StatusCode, string(body)
	}

	if status, body := get("/static/"); status != 200 || !strings.Contains(body, "static ok") {
		t.Errorf("GET /static/: expected 200 with index.html content, got %d %q", status, body)
	}

	if status, body := get("/static/about.html"); status != 200 || !strings.Contains(body, "about page") {
		t.Errorf("GET /static/about.html: expected 200 with about.html content, got %d %q", status, body)
	}

	if status, body := get("/static/css/style.css"); status != 200 || !strings.Contains(body, "color: black") {
		t.Errorf("GET /static/css/style.css: expected 200 with nested css content, got %d %q", status, body)
	}

	if status, _ := get("/static/nope.html"); status != 404 {
		t.Errorf("GET /static/nope.html: expected 404 for a missing file within the mount, got %d", status)
	}

	// css/ has no index.html -- must 404 rather than list the folder.
	if status, _ := get("/static/css/"); status != 404 {
		t.Errorf("GET /static/css/: expected 404 (no index.html, directory listing must be suppressed), got %d", status)
	}

	// .hidden-secret exists on disk but must never be served.
	if status, _ := get("/static/.hidden-secret"); status != 404 {
		t.Errorf("GET /static/.hidden-secret: expected 404 (dotfiles must be hidden), got %d", status)
	}

	if status, body := get("/api/ping"); status != 200 || body != "pong" {
		t.Errorf(`GET /api/ping: expected 200 "pong" from a route coexisting with the static mount, got %d %q`, status, body)
	}
}

// httpClientUpstreamAddr is the one address here that CANNOT be made
// dynamic. samples/http_client/http_client.caja hardcodes the URL its
// Client calls — http.newClient("http://127.0.0.1:8102", ...) — in its own
// source, and CAJA_HTTP_PORT only overrides http.listen, not an outbound
// client URL. So the fake upstream below must bind this exact address
// rather than take a random one from httptest.NewServer.
//
// The sample's own LISTEN port is dynamic like every other, so only this
// upstream pair (and the deliberately-unreachable :8103 the sample also
// names) stays fixed.
//
// Practical consequence, since it is the one that remains: two `go test`
// runs of this package overlapping in time will collide here — one of them
// fails with "address already in use" on 8102 while every other HTTP test
// in both runs passes. Run this package alone, or serially, if you need two
// runs at once. Making it dynamic would mean the sample reading its
// upstream URL from the environment, which would make it a worse example of
// http.newClient than it is a test fixture.
const httpClientUpstreamAddr = "127.0.0.1:8102"

// startFakeUpstreamServer starts a plain Go HTTP server on the fixed address
// samples/http_client's Client is configured to call, echoing the request
// method, the X-Api-Key header (to confirm Client's default headers actually
// arrived), and the request body (to confirm http.toJSON's output round-trips
// unchanged) -- enough for the tests below to assert what the Caja-side
// Client actually sent, not just that a response came back.
func startFakeUpstreamServer(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", httpClientUpstreamAddr)
	if err != nil {
		t.Fatalf("failed to bind fake upstream server on %s: %v", httpClientUpstreamAddr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/upstream", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "method=%s api_key=%s body=%s", r.Method, r.Header.Get("X-Api-Key"), string(body))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

func TestHTTPClientSampleRelaysGetRequest(t *testing.T) {
	startFakeUpstreamServer(t)
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_client")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Get("http://" + addr + "/relay-get")
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "method=GET") || !strings.Contains(string(body), "api_key=secret123") {
		t.Errorf("expected the upstream to report a GET request carrying the Client's default X-Api-Key header, got %q", body)
	}
}

func TestHTTPClientSampleRelaysPostWithJSONBody(t *testing.T) {
	startFakeUpstreamServer(t)
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_client")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Post("http://"+addr+"/relay-post", "text/plain", nil)
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
	if !strings.Contains(string(body), "method=POST") || !strings.Contains(string(body), `body={"hello":"world"}`) {
		t.Errorf(`expected the upstream to report a POST request carrying the exact JSON body http.toJSON produced, got %q`, body)
	}
}

// TestHTTPClientSampleFailsOpenOnUnreachableHost deliberately does NOT start
// a server on port 8103 -- samples/http_client's badClient targets that
// unbound port specifically to exercise Client's fail-open nullable path
// (a refused connection must return nil, not crash the handler).
func TestHTTPClientSampleFailsOpenOnUnreachableHost(t *testing.T) {
	addr, cmd, stderr := startHTTPSampleOnFreePort(t, "http_client")
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	resp, err := http.Get("http://" + addr + "/relay-fail")
	if err != nil {
		t.Fatalf("request failed: %v; stderr:\n%s", err, stderr.String())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "fallback" {
		t.Errorf(`expected 200 "fallback" (Client.get against a refused connection returns nil, not a crash), got %d %q`, resp.StatusCode, body)
	}
}
