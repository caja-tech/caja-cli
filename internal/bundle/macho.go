package bundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

// The numbers here come from Apple's mach-o/loader.h and cs_blobs.h.
const (
	machMagic         = 0xfeedfacf
	machHeaderSize    = 32
	segmentCommand    = 0x19
	signatureCommand  = 0x1d
	segmentPage       = 0x4000
	signedPage        = 4096
	directorySize     = 88
	superBlobSize     = 20
	signatureMagic    = 0xfade0cc0
	directoryMagic    = 0xfade0c02
	directoryVersion  = 0x20400
	isAdHoc           = 0x2
	isSignedByLinker  = 0x20000
	hashIsSHA256      = 2
	isMainExecutable  = 1
	signatureDataSize = 16 // of the command
)

// machO has the positions of the parts to change.
type machO struct {
	// links is the command of the last segment, which holds the tables for the
	// linker and the signature.
	links int
	// signature is the command that says where the signature is, or 0.
	signature int
	// codeSize is how much of the file the segment with the code takes.
	codeSize uint64
}

func readMachO(file []byte) (machO, error) {
	broken := errors.New("the Caja runtime is damaged")
	little := binary.LittleEndian
	found := machO{}
	at := machHeaderSize
	for range little.Uint32(file[16:]) {
		if at+8 > len(file) {
			return found, broken
		}
		size := int(little.Uint32(file[at+4:]))
		if size < 8 || at+size > len(file) {
			return found, broken
		}
		switch little.Uint32(file[at:]) {
		case segmentCommand:
			if size < 72 {
				return found, broken
			}
			switch string(bytes.TrimRight(file[at+8:at+24], "\x00")) {
			case "__TEXT":
				found.codeSize = little.Uint64(file[at+48:])
			case "__LINKEDIT":
				found.links = at
			}
		case signatureCommand:
			if size < signatureDataSize {
				return found, broken
			}
			found.signature = at
		}
		at += size
	}
	if found.links == 0 || found.codeSize == 0 {
		return found, broken
	}
	return found, nil
}

// joinMachO puts a program at the end of the last segment, before the
// signature, and signs the result again. macOS only accepts files where every
// byte belongs to a part and, on Apple silicon, is signed. This is an ad-hoc
// signature, like the one a linker makes: it doesn't say who signed. With
// codesign, anybody can replace it by one that does.
func joinMachO(name string, runtime, program []byte, point func(made []byte, start int)) ([]byte, error) {
	parts, err := readMachO(runtime)
	if err != nil {
		return nil, err
	}
	little := binary.LittleEndian
	links := runtime[parts.links:]
	linksStart := little.Uint64(links[40:])
	end := uint64(len(runtime))
	if linksStart+little.Uint64(links[48:]) != end {
		return nil, errors.New("the Caja runtime has something after its last segment")
	}
	if parts.signature != 0 {
		signature := runtime[parts.signature:]
		start, size := little.Uint32(signature[8:]), little.Uint32(signature[12:])
		if uint64(start)+uint64(size) != end {
			return nil, errors.New("the Caja runtime has something after its signature")
		}
		end = uint64(start)
	}

	made, start := add(runtime[:end], program)
	point(made, start)
	signed, size := len(made), 0
	if parts.signature != 0 {
		size = signatureSize(name, signed)
		command := made[parts.signature:]
		little.PutUint32(command[8:], uint32(signed))
		little.PutUint32(command[12:], uint32(size))
	}
	total := signed + size - int(linksStart)
	command := made[parts.links:]
	little.PutUint64(command[32:], uint64(align(total, segmentPage)))
	little.PutUint64(command[48:], uint64(total))
	if parts.signature != 0 {
		made = append(made, signature(name, made, parts.codeSize)...)
	}
	return made, nil
}

func pages(signed int) int { return (signed + signedPage - 1) / signedPage }

func signatureSize(name string, signed int) int {
	return superBlobSize + directorySize + len(name) + 1 + pages(signed)*sha256.Size
}

// signature lists the hash of every page of a file.
func signature(name string, file []byte, codeSize uint64) []byte {
	size := signatureSize(name, len(file))
	made := make([]byte, 0, size)
	number := func(numbers ...uint32) {
		for _, n := range numbers {
			made = binary.BigEndian.AppendUint32(made, n)
		}
	}
	// A list with one entry: the directory, of type 0.
	number(signatureMagic, uint32(size), 1, 0, superBlobSize)

	nameStart := uint32(directorySize)
	hashStart := nameStart + uint32(len(name)) + 1
	number(directoryMagic, uint32(size-superBlobSize), directoryVersion, isAdHoc|isSignedByLinker)
	number(hashStart, nameStart, 0, uint32(pages(len(file))), uint32(len(file)))
	// The last one is the size of a page, as a power of 2.
	made = append(made, sha256.Size, hashIsSHA256, 0, 12)
	number(0, 0, 0, 0)
	for _, n := range []uint64{0, 0, codeSize, isMainExecutable} {
		made = binary.BigEndian.AppendUint64(made, n)
	}
	made = append(append(made, name...), 0)
	for start := 0; start < len(file); start += signedPage {
		hash := sha256.Sum256(file[start:min(start+signedPage, len(file))])
		made = append(made, hash[:]...)
	}
	return made
}
