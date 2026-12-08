package mcp

import (
	"bytes"
	"testing"
)

func TestCursorSecretIsSharedAcrossServers(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	a, b := NewServer(), NewServer()
	a.SetCursorSecret(key)
	b.SetCursorSecret(key)
	cursor := a.encodeListCursor("tools/list", 100)
	if off, err := b.decodeListCursor("tools/list", cursor); err != nil || off != 100 {
		t.Fatalf("a cursor from a server with the same secret: offset %d, err %v", off, err)
	}
	if _, err := NewServer().decodeListCursor("tools/list", cursor); err == nil {
		t.Fatal("a server with its own random key accepted the cursor")
	}
}

// The server keeps its own copy, so a caller that reuses its buffer does
// not change the key cursors are checked against.
func TestCursorSecretIsCopied(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	s := NewServer()
	s.SetCursorSecret(key)
	cursor := s.encodeListCursor("tools/list", 100)
	key[0] ^= 0xff
	if _, err := s.decodeListCursor("tools/list", cursor); err != nil {
		t.Fatalf("changing the caller's slice changed the key: %v", err)
	}
}
