// Package bundle makes an executable out of the Caja runtime and a program.
//
// The runtime holds a slot: a marker, and then two numbers that say where in
// its own file the program is. They are 0 in the runtime as it is built. Since
// the slot has the position, it doesn't matter what a tool adds to the file
// later, such as a signature.
package bundle

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// marker starts the slot. runtime/caja-rt/src/bundle.rs has the same.
var marker = []byte("caja program at\x00")

// alignment is for whatever comes after the program.
const alignment = 16

// Target is what an executable runs on, with the names that Go uses.
type Target struct{ OS, Arch string }

func (t Target) String() string { return t.OS + "/" + t.Arch }

// Write makes an executable file from the bytes of a runtime and a program in
// IL.
func Write(output string, runtime, program []byte) error {
	made, err := join(filepath.Base(output), runtime, program)
	if err != nil {
		return err
	}
	// macOS remembers the signature of a file that ran, and would kill a new
	// program written over it. A new file has no such past.
	file, err := os.CreateTemp(filepath.Dir(output), "."+filepath.Base(output)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(made)
	if err := errors.Join(err, file.Chmod(0755), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), output)
}

func join(name string, runtime, program []byte) ([]byte, error) {
	target, err := TargetOf(runtime)
	if err != nil {
		return nil, err
	}
	slot := bytes.Index(runtime, marker)
	numbers := slot + len(marker)
	if slot < 0 || bytes.Contains(runtime[numbers:], marker) || len(runtime) < numbers+16 {
		return nil, errors.New("this version of the Caja runtime can't hold a program")
	}
	if binary.LittleEndian.Uint64(runtime[numbers:]) != 0 {
		return nil, errors.New("this Caja runtime already holds a program")
	}
	point := func(made []byte, start int) {
		binary.LittleEndian.PutUint64(made[numbers:], uint64(start))
		binary.LittleEndian.PutUint64(made[numbers+8:], uint64(len(program)))
	}
	if target.OS == "darwin" {
		return joinMachO(name, runtime, program, point)
	}
	// Linux and Windows ignore what comes after the parts they know.
	made, start := add(runtime, program)
	point(made, start)
	return made, nil
}

// add puts a program after some bytes, without changing those, and tells where
// it starts.
func add(before, program []byte) (made []byte, start int) {
	start = align(len(before), alignment)
	made = make([]byte, align(start+len(program), alignment))
	copy(made, before)
	copy(made[start:], program)
	return made, start
}

func align(position, to int) int { return (position + to - 1) / to * to }

// TargetOf tells what an executable runs on.
func TargetOf(executable []byte) (Target, error) {
	unknown := errors.New("the Caja runtime isn't an executable for a known system")
	if len(executable) < 64 {
		return Target{}, unknown
	}
	little := binary.LittleEndian
	arch := func(number uint32, amd64, arm64 uint32) string {
		switch number {
		case amd64:
			return "amd64"
		case arm64:
			return "arm64"
		}
		return ""
	}
	target := Target{}
	switch {
	case bytes.HasPrefix(executable, []byte("\x7fELF\x02\x01")):
		target = Target{"linux", arch(uint32(little.Uint16(executable[18:])), 62, 183)}
	case bytes.HasPrefix(executable, []byte("MZ")):
		header := int64(little.Uint32(executable[60:]))
		if header+6 <= int64(len(executable)) && string(executable[header:header+4]) == "PE\x00\x00" {
			target = Target{"windows", arch(uint32(little.Uint16(executable[header+4:])), 0x8664, 0xaa64)}
		}
	case little.Uint32(executable) == machMagic:
		target = Target{"darwin", arch(little.Uint32(executable[4:]), 0x01000007, 0x0100000c)}
	}
	if target.Arch == "" {
		return Target{}, unknown
	}
	return target, nil
}

// Read returns the program in an executable, or an error if it has none.
func Read(executable []byte) ([]byte, error) {
	slot := bytes.Index(executable, marker)
	if slot < 0 || len(executable) < slot+len(marker)+16 {
		return nil, errors.New("this isn't a Caja program")
	}
	numbers := executable[slot+len(marker):]
	start, length := binary.LittleEndian.Uint64(numbers), binary.LittleEndian.Uint64(numbers[8:])
	size := uint64(len(executable))
	if start == 0 || start > size || length > size-start {
		return nil, fmt.Errorf("this Caja program is damaged")
	}
	return executable[start : start+length], nil
}
