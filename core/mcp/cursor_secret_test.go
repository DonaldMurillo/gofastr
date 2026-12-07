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
