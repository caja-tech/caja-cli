package ilruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"caja-cli/internal/bundle"
)

// packed makes an npm package with one file.
func packed(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	zipped := gzip.NewWriter(&archive)
	files := tar.NewWriter(zipped)
	if err := files.WriteHeader(&tar.Header{Name: name, Size: int64(len(content)), Mode: 0755}); err != nil {
		t.Fatal(err)
	}
	_, _ = files.Write(content)
	files.Close()
	zipped.Close()
	return archive.Bytes()
}

func TestForTargetDownloads(t *testing.T) {
	// Any system but this one, which wouldn't need a download.
	target := bundle.Target{OS: "windows", Arch: "arm64"}
	executable := make([]byte, 256)
	copy(executable, "MZ")
	executable[60] = 128
	copy(executable[128:], "PE\x00\x00\x64\xaa")

	archive := packed(t, "package/bin/caja-rt.exe", executable)
	sum := sha512.Sum512(archive)
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
	requests := 0
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.EscapedPath() {
		case "/@caja%2fcli-win32-arm64/1.2.3":
			fmt.Fprintf(w, `{"dist": {"tarball": "%s/file.tgz", "integrity": "%s"}}`, server.URL, integrity)
		case "/file.tgz":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := registry
	registry = server.URL
	defer func() { registry = before }()
	t.Setenv(PathVariable, "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())

	fails := func(version string, target bundle.Target, want string) {
		t.Helper()
		if _, err := ForTarget(target, version); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	fails("dev", target, "development version")
	fails("9.9.9", target, "404")
	fails("1.2.3", bundle.Target{OS: "plan9", Arch: "arm64"}, "no Caja runtime for plan9/arm64")
	right := integrity
	integrity = "sha512-AAAA"
	fails("1.2.3", target, "checksum")
	integrity = right

	for range 2 {
		got, err := ForTarget(target, "1.2.3")
		if err != nil || !bytes.Equal(got, executable) {
			t.Fatalf("got %d bytes, %v", len(got), err)
		}
	}
	// One for the failure without a package, and two for each download.
	if requests != 5 {
		t.Errorf("it made %d requests; the second time needs none", requests)
	}
}
