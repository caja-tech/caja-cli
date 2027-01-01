package conformance

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"caja-cli/internal/ilruntime"
	"caja-cli/internal/ilruntime/runtimetest"
	"caja-cli/internal/pipeline/il"
)

// server is a Caja program that listens. The tests here check what section 9 of
// IL.md says; samples_http_test.go has the ones of the samples.
type server struct {
	t       *testing.T
	command *exec.Cmd
	address string
	stderr  *os.File
}

// compile writes a program's IL next to its source, and returns its path.
func compile(t *testing.T, folder, source string) string {
	t.Helper()
	path := filepath.Join(folder, "main.caja")
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	module, err := il.Generate(parse(t, path))
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(folder, "main.cajail")
	if err := os.WriteFile(path, []byte(module.String()), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func start(t *testing.T, folder, source string, environment ...string) *server {
	t.Helper()
	return startWith(t, folder, source, nil, environment...)
}

// startWith is start with options for the runtime.
func startWith(t *testing.T, folder, source string, options []string, environment ...string) *server {
	t.Helper()
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	command := exec.Command(runtimetest.Build(t), append(options, compile(t, folder, source))...)
	command.Dir, command.Stderr = folder, stderr
	command.Env = append(os.Environ(), fmt.Sprintf("%s=%d", ilruntime.PortVariable, port))
	command.Env = append(command.Env, environment...)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
		stderr.Close()
	})
	s := &server{t: t, command: command, address: fmt.Sprintf("127.0.0.1:%d", port), stderr: stderr}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if connection, err := net.Dial("tcp", s.address); err == nil {
			connection.Close()
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server didn't start:\n%s", s.errors())
		}
	}
}

func (s *server) errors() string {
	text, _ := os.ReadFile(s.stderr.Name())
	return string(text)
}

// ask sends a request without following redirects.
func (s *server) ask(method, path string, headers ...string) (*http.Response, string) {
	s.t.Helper()
	request, err := http.NewRequest(method, "http://"+s.address+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	for i := 0; i < len(headers); i += 2 {
		request.Header.Add(headers[i], headers[i+1])
	}
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		s.t.Fatalf("%s %s: %v\n%s", method, path, err, s.errors())
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return response, string(body)
}

func (s *server) expect(method, path string, status int, body string, headers ...string) *http.Response {
	s.t.Helper()
	response, got := s.ask(method, path, headers...)
	if response.StatusCode != status || got != body {
		s.t.Errorf("%s %s: got %d %q, want %d %q\n%s", method, path, response.StatusCode, got, status, body, s.errors())
	}
	return response
}

// send writes bytes to a new connection and returns all that comes back.
func (s *server) send(text string) string {
	s.t.Helper()
	connection, err := net.Dial("tcp", s.address)
	if err != nil {
		s.t.Fatal(err)
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := connection.Write([]byte(text)); err != nil {
		s.t.Fatal(err)
	}
	got, err := io.ReadAll(connection)
	if err != nil {
		s.t.Errorf("%q: %v", text, err)
	}
	return string(got)
}

// stop asks the program to stop, and returns how it ended.
func (s *server) stop(signals ...os.Signal) error {
	s.t.Helper()
	for _, signal := range signals {
		if err := s.command.Process.Signal(signal); err != nil {
			s.t.Fatal(err)
		}
	}
	return s.command.Wait()
}

const routesProgram = `import "http"
import "log"
import "time"
import "array"
let router = http.newRouter()
let add = fn(name: String) -> http.Middleware {
	return fn(next: http.Handler) -> http.Handler {
		return fn(req: http.Request) -> http.Response {
			let response = next(req)
			return http.text(response.status, name + "(" + response.body + ")")
		}
	}
}
router.get("/plain/:id", fn(req: http.Request) -> http.Response {
	return http.ok(req.method + " " + req.path + " " + req.pathParams["id"])
})
router.use(add("a"))
router.use(add("b"))
let post = router.post
post("/body", fn(req: http.Request) -> http.Response { return http.ok(req.body) })
router.get("/fail", fn(req: http.Request) -> http.Response {
	let none: [String] = []
	return http.ok(array.head(none))
})
router.get("/status/:code", fn(req: http.Request) -> http.Response {
	return http.Response{status: 42, headers: {}, body: ""}
})
router.get("/slow", fn(req: http.Request) -> http.Response {
	time.sleep(time.milliseconds(700))
	return http.ok("slow")
})
router.get("/busy", fn(req: http.Request) -> http.Response {
	let count = fn(n: Number) -> Number {
		if (n == 0) { return 0 }
		return count(n - 1)
	}
	return http.text(200, "busy ${count(3000000)}")
})
router.get("/folder/", fn(req: http.Request) -> http.Response { return http.ok(req.path) })
http.listen(router, 1)
`

func TestServer(t *testing.T) {
	s := start(t, t.TempDir(), routesProgram)

	response := s.expect("GET", "/plain/x%20y", 200, "a(b(GET /plain/x y x y))")
	if kind := response.Header.Get("Content-Type"); kind != "text/plain; charset=utf-8" {
		t.Errorf("got the type %q", kind)
	}
	if _, err := http.ParseTime(response.Header.Get("Date")); err != nil {
		t.Error(err)
	}
	response = s.expect("HEAD", "/plain/7", 200, "")
	if response.ContentLength != int64(len("a(b(HEAD /plain/7 7))")) {
		t.Errorf("HEAD says that the length is %d", response.ContentLength)
	}
	s.expect("GET", "/nothing", 404, "404 page not found\n")
	response = s.expect("DELETE", "/body", 405, "Method Not Allowed\n")
	if allow := response.Header.Get("Allow"); allow != "POST" {
		t.Errorf("got Allow: %q", allow)
	}
	for path, want := range map[string]string{
		"/folder?a=1": "/folder/?a=1", "/plain//7": "/plain/7", "/a/../plain/7": "/plain/7", `/x/../\evil.com`: "/%5Cevil.com",
	} {
		answer := s.send("GET " + path + " HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		if !strings.HasPrefix(answer, "HTTP/1.1 301 ") || !strings.Contains(answer, "\r\nLocation: "+want+"\r\n") {
			t.Errorf("%s: got %q, want a redirect to %s", path, answer, want)
		}
	}
	s.expect("GET", "/folder/deep/er", 200, "a(b(/folder/deep/er))")

	// An error ends only the request that it happens in.
	s.expect("GET", "/fail", 500, "internal server error\n")
	s.expect("GET", "/status/1", 500, "internal server error\n")
	for _, want := range []string{"main.caja:23", "a response can't have the status 42"} {
		if errors := s.errors(); !strings.Contains(errors, want) {
			t.Errorf("stderr doesn't say %q:\n%s", want, errors)
		}
	}
}

func TestServerRunsRequestsTogether(t *testing.T) {
	s := start(t, t.TempDir(), routesProgram)
	begin := time.Now()
	done := make(chan string)
	for range 20 {
		go func() {
			_, body := s.ask("GET", "/slow")
			done <- body
		}()
	}
	go func() {
		_, body := s.ask("GET", "/busy")
		done <- body
	}()
	// While one is busy and the others sleep, there is time for this one.
	time.Sleep(100 * time.Millisecond)
	s.expect("GET", "/plain/1", 200, "a(b(GET /plain/1 1))")
	if passed := time.Since(begin); passed > 600*time.Millisecond {
		t.Errorf("a short request had to wait for %v", passed)
	}
	for range 21 {
		if body := <-done; body != "a(b(slow))" && body != "a(b(busy 0))" {
			t.Errorf("got %q", body)
		}
	}
}

func TestServerStops(t *testing.T) {
	const source = `import "http"
import "cast"
import "log"
import "time"
let router = http.newRouter()
router.get("/wait/:time", fn(req: http.Request) -> http.Response {
	time.sleep(time.milliseconds(cast.to(req.pathParams["time"], 0)))
	return http.ok("done")
})
let loop = fn(n: Number) -> Number {
	if (n < 0) { return n }
	return loop(n + 1)
}
router.get("/loop", fn(req: http.Request) -> http.Response { return http.ok("${loop(0)}") })
http.listen(router, 1)
log.info("after", "the server")
`
	folder := t.TempDir()

	t.Run("after the requests it has", func(t *testing.T) {
		t.Parallel()
		s := start(t, t.TempDir(), source)
		// This one keeps its connection, without a request.
		idle, err := net.Dial("tcp", s.address)
		if err != nil {
			t.Fatal(err)
		}
		defer idle.Close()
		done := make(chan *http.Response)
		go func() { done <- s.expect("GET", "/wait/1500", 200, "done") }()
		time.Sleep(200 * time.Millisecond)
		// caja passes on Ctrl+C, so it can arrive twice.
		ended := make(chan error)
		go func() { ended <- s.stop(os.Interrupt, os.Interrupt) }()
		time.Sleep(400 * time.Millisecond)
		if connection, err := net.Dial("tcp", s.address); err == nil {
			connection.Close()
			t.Error("it accepts connections although it is stopping")
		}
		if response := <-done; !response.Close {
			t.Error("the answer doesn't say that the connection closes")
		}
		if err := <-ended; err != nil {
			t.Errorf("got %v\n%s", err, s.errors())
		}
	})
	t.Run("at once when asked again", func(t *testing.T) {
		t.Parallel()
		s := start(t, t.TempDir(), source)
		go func() { _, _ = http.Get("http://" + s.address + "/wait/9000") }()
		time.Sleep(200 * time.Millisecond)
		begin := time.Now()
		if err := s.command.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1500 * time.Millisecond)
		err := s.stop(syscall.SIGTERM)
		if code := s.command.ProcessState.ExitCode(); code != 143 || time.Since(begin) > 4*time.Second {
			t.Errorf("got %v after %v", err, time.Since(begin))
		}
	})
	t.Run("in spite of a request that never ends", func(t *testing.T) {
		t.Parallel()
		s := start(t, t.TempDir(), source)
		go func() { _, _ = http.Get("http://" + s.address + "/loop") }()
		time.Sleep(200 * time.Millisecond)
		err := s.stop(syscall.SIGTERM)
		if err == nil || !strings.Contains(s.errors(), "error: the server stopped, but 1 of its requests did not end in 10 seconds") {
			t.Errorf("got %v\n%s", err, s.errors())
		}
	})
	t.Run("and the program goes on", func(t *testing.T) {
		t.Parallel()
		command := exec.Command(runtimetest.Build(t), compile(t, folder, source))
		command.Env = append(os.Environ(), fmt.Sprintf("%s=%d", ilruntime.PortVariable, freePort(t)))
		var output bytes.Buffer
		command.Stdout = &output
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		_ = command.Process.Signal(syscall.SIGTERM)
		if err := command.Wait(); err != nil || output.String() != "[INFO] after the server\n" {
			t.Errorf("got %v, %q", err, &output)
		}
	})
}

func TestServerReadsRequests(t *testing.T) {
	s := start(t, t.TempDir(), routesProgram)
	post := "POST /body HTTP/1.1\r\nHost: a\r\n"
	for text, want := range map[string]string{
		post + "Connection: close\r\nContent-Length: 5\r\n\r\nhéy!":                                        "200 a(b(héy!))",
		post + "Connection: close\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\r\n3;x\r\ncde\r\n0\r\n\r\n": "200 a(b(abcde))",
		post + "Connection: close\r\nExpect: 100-continue\r\nContent-Length: 1\r\n\r\nx":                   "100 200 a(b(x))",
		// Two requests at once.
		post + "Content-Length: 1\r\n\r\n1" + post + "Connection: close\r\nContent-Length: 1\r\n\r\n2": "200 a(b(1)) 200 a(b(2))",
		"GET http://a/plain/1 HTTP/1.0\r\n\r\n":                                                        "200 a(b(GET /plain/1 1))",
		"GET /plain/1 HTTP/1.0\r\nConnection: keep-alive\r\n\r\nGET /plain/2 HTTP/1.0\r\n\r\n":         "200 a(b(GET /plain/1 1)) 200 a(b(GET /plain/2 2))",
		// What two servers in a row could understand in different ways.
		post + "Content-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n": "400 Bad Request\n",
		post + "Content-Length: 1\r\nContent-Length: 2\r\n\r\nab":                 "400 Bad Request\n",
		post + "Content-Length : 1\r\n\r\na":                                      "400 Bad Request\n",
		"GET /plain/1 HTTP/1.1\r\n\r\n":                                           "400 Bad Request\n",
		"GET /plain/1 HTTP/1.1\r\nHost: a\r\nHost: b\r\n\r\n":                     "400 Bad Request\n",
		"GET  /plain/1 HTTP/1.1\r\nHost: a\r\n\r\n":                               "400 Bad Request\n",
		"GET /plain/%zz HTTP/1.1\r\nHost: a\r\n\r\n":                              "400 Bad Request\n",
		"GET /plain/1 HTTP/2.0\r\nHost: a\r\n\r\n":                                "505 HTTP Version Not Supported\n",
		post + "Content-Length: 99999999999\r\n\r\n":                              "413 Content Too Large\n",
	} {
		reader := bufio.NewReader(strings.NewReader(s.send(text)))
		var got []string
		for {
			response, err := http.ReadResponse(reader, nil)
			if err != nil {
				break
			}
			body, _ := io.ReadAll(response.Body)
			answer := fmt.Sprint(response.StatusCode)
			if len(body) > 0 {
				answer += " " + string(body)
			}
			got = append(got, answer)
		}
		if got := strings.Join(got, " "); got != want {
			t.Errorf("%q:\ngot  %q\nwant %q", text, got, want)
		}
	}
	// Nothing of that has harmed it.
	s.expect("GET", "/plain/1", 200, "a(b(GET /plain/1 1))")
}

func TestServerServesFiles(t *testing.T) {
	folder := t.TempDir()
	for name, text := range map[string]string{
		"secret": "secret", "public/index.html": "<p>home</p>", "public/a b.txt": "0123456789",
		"public/data": "\x00\x01", "public/.env": "hidden", "public/empty/x.css": "a{}",
	} {
		path := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	large := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	if err := os.WriteFile(filepath.Join(folder, "public", "big.bin"), large, 0644); err != nil {
		t.Fatal(err)
	}
	s := start(t, folder, `import "http"
let router = http.newRouter()
router.static("/files", "public")
router.get("/files/route", fn(req: http.Request) -> http.Response { return http.ok("<b>route</b>") })
http.listen(router, 1)
`)
	missing := "404 page not found\n"
	response := s.expect("GET", "/files/", 200, "<p>home</p>")
	if kind := response.Header.Get("Content-Type"); kind != "text/html; charset=utf-8" {
		t.Errorf("got the type %q", kind)
	}
	s.expect("GET", "/files/", 304, "", "If-Modified-Since", response.Header.Get("Last-Modified"))
	response = s.expect("GET", "/files/route", 200, "<b>route</b>")
	if kind := response.Header.Get("Content-Type"); kind != "text/html; charset=utf-8" {
		t.Errorf("got the type %q", kind)
	}
	response = s.expect("GET", "/files/data", 200, "\x00\x01")
	if kind := response.Header.Get("Content-Type"); kind != "application/octet-stream" {
		t.Errorf("got the type %q", kind)
	}
	response = s.expect("GET", "/files/a%20b.txt", 206, "234", "Range", "bytes=2-4")
	if part := response.Header.Get("Content-Range"); part != "bytes 2-4/10" {
		t.Errorf("got the range %q", part)
	}
	s.expect("GET", "/files/a%20b.txt", 416, "Range Not Satisfiable\n", "Range", "bytes=10-")
	s.expect("HEAD", "/files/a%20b.txt", 200, "")
	s.expect("POST", "/files/a%20b.txt", 405, "Method Not Allowed\n")
	if _, got := s.ask("GET", "/files/big.bin"); got != string(large) {
		t.Errorf("a big file came back with %d bytes", len(got))
	}
	for _, path := range []string{
		"/files/none", "/files/.env", "/files/%2eenv", "/files/empty/", "/files/empty", "/files/%2e%2e/secret",
		"/files/..%2fsecret", "/files/a%20b.txt/", "/files/a%20b.txt/x", "/files/x%00", "/files/%5c..%5csecret",
	} {
		s.expect("GET", path, 404, missing)
	}
}

func TestServerProblems(t *testing.T) {
	handler := `fn(req: http.Request) -> http.Response { return http.ok("") }`
	for source, want := range map[string]string{
		`router.get("/a", ` + handler + ")\n" + `router.get("/a", ` + handler + ")\nhttp.listen(router, 1)": "there are two routes for the same paths: GET /a and GET /a",
		`router.get("a", ` + handler + ")\nhttp.listen(router, 1)":                                          "invalid path 'a': it has to start with '/'",
		"http.listen(router, 99999)":                                 "invalid port 99999",
		`http.newClient("a.com", {})`:                                "invalid URL 'a.com': it has to start with http:// or https://",
		`http.newClient("http://a.com", {"A": "b\nHost: evil.com"})`: "the header 'A' has a line break in its value",
	} {
		path := compile(t, t.TempDir(), "import \"http\"\nlet router = http.newRouter()\n"+source+"\n")
		t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
		var stderr bytes.Buffer
		err := ilruntime.Run(t.Context(), path, ilruntime.Options{Stderr: &stderr})
		if err == nil || !strings.Contains(stderr.String(), want) || !strings.Contains(stderr.String(), "main.caja:") {
			t.Errorf("%s:\ngot %v, %s\nwant %s", source, err, &stderr, want)
		}
	}
}

// TestTraceOfWaiting traces a built-in that gives its result later, and a
// request.
func TestTraceOfWaiting(t *testing.T) {
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hi"))
	}))
	defer service.Close()
	path := compile(t, t.TempDir(), `import "http"
import "log"
let client = http.newClient("`+service.URL+`", {})
let response = client.get("/a")
log.info("body", response?.body)
`)
	var stdout, stderr bytes.Buffer
	err := ilruntime.Run(t.Context(), path, ilruntime.Options{
		Stdout: &stdout, Stderr: &stderr, Trace: ilruntime.Trace{Format: "text"},
	})
	if err != nil || stdout.String() != "[INFO] body hi\n" {
		t.Fatalf("got %q, %v, %s", &stdout, err, &stderr)
	}
	last := -1
	for _, want := range []string{`http.send(client, "GET", "/a"`, "http.send(...) gives Response {", "response = Response {", `log.info("body", "hi")`} {
		at := strings.Index(stderr.String(), want)
		if at <= last {
			t.Errorf("%q is missing or too early in\n%s", want, &stderr)
		}
		last = at
	}
}

// makeCertificate returns a certificate for 127.0.0.1, and the file of the
// authority that signed it. The one that httptest has is both at once, which
// the runtime rejects.
func makeCertificate(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	sign := func(template, parent *x509.Certificate, key, parentKey *ecdsa.PrivateKey) []byte {
		template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	newKey := func() *ecdsa.PrivateKey {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	rootKey, key := newKey(), newKey()
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	authority := sign(root, root, rootKey, rootKey)
	leaf := sign(&x509.Certificate{
		SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, root, key, rootKey)
	return tls.Certificate{Certificate: [][]byte{leaf}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authority})
}

func TestClient(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "other key=%s", r.Header.Get("X-Key"))
	}))
	defer other.Close()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/echo":
			w.Header().Set("X-Reply", "yes")
			w.WriteHeader(201)
			fmt.Fprintf(w, "%s %s key=%s body=%s", r.Method, r.URL.RawQuery, r.Header.Get("X-Key"), body)
		case "/chunks":
			for i := range 3 {
				fmt.Fprint(w, i)
				w.(http.Flusher).Flush()
			}
		case "/see":
			http.Redirect(w, r, "echo?from=see", http.StatusSeeOther)
		case "/moved":
			http.Redirect(w, r, "/echo?from=moved", http.StatusPermanentRedirect)
		case "/away":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/cut":
			w.Header().Set("Content-Length", "10")
			fmt.Fprint(w, "cut")
		case "/slow":
			time.Sleep(500 * time.Millisecond)
			fmt.Fprint(w, "slow")
		}
	})
	plain, secure := httptest.NewServer(handler), httptest.NewUnstartedServer(handler)
	certificate, authority := makeCertificate(t)
	secure.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	secure.Config.ErrorLog = log.New(io.Discard, "", 0)
	secure.StartTLS()
	defer plain.Close()
	defer secure.Close()
	folder := t.TempDir()
	trusted := filepath.Join(folder, "trusted.pem")
	if err := os.WriteFile(trusted, authority, 0644); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(secure.Listener.Addr().String())

	path := compile(t, folder, fmt.Sprintf(`import "http"
import "log"
import "time"
let run = fn(client: http.Client) -> Nothing {
	let show = fn(response: http.Response?) -> Nothing { log.info("got", response?.status)
		log.info("body", response?.body) }
	show(client.get("/echo?a=b c"))
	show(client.post("echo", "héllo"))
	show(client.delete("/echo"))
	show(client.get("/chunks"))
	show(client.post("/see", "x"))
	show(client.post("/moved", "x"))
	show(client.get("/away"))
	show(client.get("/loop"))
	show(client.get("/cut"))
	log.info("header", client.put("/echo", "")?.headers["X-Reply"])
}
run(http.newClient("%s/", {"X-Key": "k"}))
let secure = http.newClient("%s", {"X-Key": "k"})
run(secure)
log.info("wrong name", http.newClient("https://localhost:%s", {}).get("/echo"))
let start = time.now()
let a = async secure.get("/slow")
let b = async secure.get("/slow")
let c = async secure.get("/slow")
await a & b & c
log.info("together", time.toMilliseconds(time.since(start)) < 1200)
`, plain.URL, secure.URL, port))
	want := `[INFO] got 201
[INFO] body GET a=b%20c key=k body=
[INFO] got 201
[INFO] body POST  key=k body=héllo
[INFO] got 201
[INFO] body DELETE  key=k body=
[INFO] got 200
[INFO] body 012
[INFO] got 201
[INFO] body GET from=see key=k body=
[INFO] got 201
[INFO] body POST from=moved key=k body=x
[INFO] got 200
[INFO] body other key=
[INFO] got nil
[INFO] body nil
[INFO] got nil
[INFO] body nil
[INFO] header yes
`
	run := func() (string, string) {
		var stdout, stderr bytes.Buffer
		if err := ilruntime.Run(t.Context(), path, ilruntime.Options{Stdout: &stdout, Stderr: &stderr}); err != nil {
			t.Fatalf("%v\n%s", err, &stderr)
		}
		return stdout.String(), stderr.String()
	}
	t.Setenv(ilruntime.PathVariable, runtimetest.Build(t))
	t.Setenv("SSL_CERT_FILE", trusted)
	all := want + want + "[INFO] wrong name nil\n[INFO] together true\n"
	if got, _ := run(); got != all {
		t.Errorf("got\n%s\nwant\n%s", got, all)
	}
	// Without the certificate, nothing goes to the secure server.
	t.Setenv("SSL_CERT_FILE", filepath.Join(folder, "main.caja"))
	nothing := strings.Repeat("[INFO] got nil\n[INFO] body nil\n", 9) + "[INFO] header nil\n"
	if got, _ := run(); got != want+nothing+"[INFO] wrong name nil\n[INFO] together true\n" {
		t.Errorf("without the certificate, got\n%s", got)
	}
}

const limitsProgram = `import "http"
import "array"
import "time"
let router = http.newRouter()
let everyone = fn(req: http.Request) -> String { return "é\r\n" + req.query["key"] }
let one = http.concurrencyLimiter(1, everyone)
router.get("/fail", one(fn(req: http.Request) -> http.Response {
	let none: [String] = []
	return http.ok(array.head(none))
}))
router.get("/wait", one(fn(req: http.Request) -> http.Response {
	time.sleep(time.milliseconds(400))
	return http.ok("waited")
}))
router.get("/free", fn(req: http.Request) -> http.Response { return http.ok("free") })
router.get("/shared", http.distributedRateLimiter(5, 60, everyone)(fn(req: http.Request) -> http.Response {
	return http.ok("shared")
}))
http.listen(router, 1)
`

func TestServerLimitsRequests(t *testing.T) {
	s := start(t, t.TempDir(), limitsProgram)
	// A request that fails must not keep its place.
	for range 3 {
		s.expect("GET", "/fail?key=a", 500, "internal server error\n")
	}
	done := make(chan bool)
	go func() {
		s.expect("GET", "/wait?key=a", 200, "waited")
		close(done)
	}()
	time.Sleep(150 * time.Millisecond)
	s.expect("GET", "/wait?key=a", 429, "too many concurrent requests")
	s.expect("GET", "/fail?key=b", 500, "internal server error\n")
	<-done
	s.expect("GET", "/wait?key=a", 200, "waited")
}

// TestServerAsksRedis uses a stand-in, which gives one answer and then closes
// the connection, or keeps it.
func TestServerAsksRedis(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	type step struct {
		answer string
		closes bool
	}
	steps, asked := make(chan step, 100), make(chan string, 100)
	connections := make(chan bool, 100)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connections <- true
			go func() {
				defer connection.Close()
				buffer := make([]byte, 4096)
				for {
					// Each command is small enough for one read.
					count, err := connection.Read(buffer)
					if err != nil {
						return
					}
					asked <- string(buffer[:count])
					step := <-steps
					if step.answer == "" {
						time.Sleep(time.Second)
						return
					}
					_, _ = io.WriteString(connection, step.answer)
					if step.closes {
						return
					}
				}
			}()
		}
	}()
	s := start(t, t.TempDir(), limitsProgram, "CAJA_REDIS_ADDR="+listener.Addr().String())
	expect := func(status int, body, remaining string) {
		t.Helper()
		response := s.expect("GET", "/shared?key=k", status, body)
		if got := response.Header.Get("X-RateLimit-Remaining"); got != remaining {
			t.Errorf("got %q remaining, want %q", got, remaining)
		}
	}

	steps <- step{answer: "*2\r\n:1\r\n:60\r\n"}
	expect(200, "shared", "4")
	command := <-asked
	if !strings.HasPrefix(command, "*5\r\n$4\r\nEVAL\r\n") ||
		!strings.HasSuffix(command, "\r\n$1\r\n1\r\n$25\r\ncaja:ratelimit:5:60:é\r\nk\r\n$2\r\n60\r\n") {
		t.Errorf("got the command %q", command)
	}
	steps <- step{answer: "*2\r\n:6\r\n:7\r\n", closes: true}
	expect(429, "too many requests", "0")
	if count := len(connections); count != 1 {
		t.Errorf("it made %d connections for two requests in a row", count)
	}
	// It connects again when Redis has closed the connection.
	time.Sleep(50 * time.Millisecond)
	steps <- step{answer: "*2\r\n:2\r\n:60\r\n"}
	expect(200, "shared", "3")

	// Whatever goes wrong, the request may go on.
	steps <- step{answer: "-ERR unknown command\r\n"}
	expect(200, "shared", "")
	begin := time.Now()
	steps <- step{}
	done := make(chan bool)
	go func() {
		expect(200, "shared", "")
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	s.expect("GET", "/free", 200, "free")
	if passed := time.Since(begin); passed > 180*time.Millisecond {
		t.Errorf("another request had to wait for %v", passed)
	}
	<-done
	if passed := time.Since(begin); passed > 800*time.Millisecond {
		t.Errorf("it waited %v for Redis", passed)
	}
}
