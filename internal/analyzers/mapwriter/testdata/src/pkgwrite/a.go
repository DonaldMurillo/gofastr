package pkgwrite

import (
	"bytes"
	"encoding/binary"

	"pkgwrite/store"
)

// Order does not matter: each key is stored on its own.
func Save(m map[string]int) {
	for k, v := range m {
		store.Write(k, v)
	}
}

// Order does not matter: each entry goes to its own buffer.
func Pack(m map[string]uint32) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range m {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], v)
		out[k] = b[:]
	}
	return out
}

func Headers(bufs map[string]*bytes.Buffer, hdr uint32) {
	for _, b := range bufs {
		binary.Write(b, binary.BigEndian, hdr)
	}
}
