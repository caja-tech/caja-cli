package ilruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"caja-cli/internal/bundle"
)

// registry has a package for each system, with caja and caja-rt for it.
var registry = "https://registry.npmjs.org"

// mostBytes is far more than any package needs.
const mostBytes = 200 << 20

// npm has names of its own for systems and processors.
var (
	npmSystems    = map[string]string{"darwin": "darwin", "linux": "linux", "windows": "win32"}
	npmProcessors = map[string]string{"amd64": "x64", "arm64": "arm64"}
)

// ForTarget returns the bytes of the runtime for a system, which can be
// another than this one. That one comes from the npm package with the same
// version as caja, and is kept for the next time.
func ForTarget(target bundle.Target, version string) ([]byte, error) {
	isHost := target == bundle.Target{OS: runtime.GOOS, Arch: runtime.GOARCH}
	if isHost || os.Getenv(PathVariable) != "" {
		path, err := Locate()
		if err != nil {
			return nil, err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		found, err := bundle.TargetOf(content)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if found != target {
			return nil, fmt.Errorf("%s is a runtime for %s, not for %s", path, found, target)
		}
		return content, nil
	}
	system, processor := npmSystems[target.OS], npmProcessors[target.Arch]
	if system == "" || processor == "" {
		return nil, fmt.Errorf("there is no Caja runtime for %s: the systems are darwin, linux and windows, on amd64 or arm64", target)
	}
	if version == "" || version == "dev" {
		return nil, fmt.Errorf("this caja is a development version, so there is no runtime for %s to download: set %s to one", target, PathVariable)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	name := "caja-rt"
	if target.OS == "windows" {
		name += ".exe"
	}
	kept := filepath.Join(home, ".caja", "runtime", version, system+"-"+processor, name)
	if content, err := os.ReadFile(kept); err == nil {
		return content, nil
	}
	fmt.Fprintf(os.Stderr, "Downloading the Caja runtime for %s...\n", target)
	content, err := download("@caja/cli-"+system+"-"+processor, version, name)
	if err != nil {
		return nil, fmt.Errorf("can't download the Caja runtime for %s: %w", target, err)
	}
	if found, err := bundle.TargetOf(content); err != nil || found != target {
		return nil, fmt.Errorf("the package for %s holds another runtime", target)
	}
	// Not being able to keep it is no reason to fail.
	_ = keep(kept, content)
	return content, nil
}

// keep writes a file in one step, since another caja could be reading it.
func keep(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "new-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(content)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// download returns a file from the bin folder of an npm package.
func download(name, version, file string) ([]byte, error) {
	// The registry wants the name in one part.
	about, err := get(registry + "/" + strings.Replace(name, "/", "%2f", 1) + "/" + version)
	if err != nil {
		return nil, err
	}
	var found struct {
		Dist struct{ Tarball, Integrity string }
	}
	if err := json.Unmarshal(about, &found); err != nil {
		return nil, fmt.Errorf("the registry's answer isn't valid: %w", err)
	}
	archive, err := get(found.Dist.Tarball)
	if err != nil {
		return nil, err
	}
	encoded, ok := strings.CutPrefix(found.Dist.Integrity, "sha512-")
	want, err := base64.StdEncoding.DecodeString(encoded)
	got := sha512.Sum512(archive)
	if !ok || err != nil || subtle.ConstantTimeCompare(got[:], want) != 1 {
		return nil, errors.New("the package doesn't match its checksum")
	}
	return unpack(archive, "package/bin/"+file)
}

func get(url string) ([]byte, error) {
	client := http.Client{Timeout: 5 * time.Minute}
	response, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, response.Status)
	}
	content, err := io.ReadAll(io.LimitReader(response.Body, mostBytes+1))
	if err == nil && len(content) > mostBytes {
		err = fmt.Errorf("%s is too big", url)
	}
	return content, err
}

func unpack(archive []byte, name string) ([]byte, error) {
	unzipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	for files := tar.NewReader(unzipped); ; {
		header, err := files.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("the package has no %s", name)
		}
		if err != nil {
			return nil, err
		}
		if header.Name == name {
			return io.ReadAll(io.LimitReader(files, mostBytes))
		}
	}
}
