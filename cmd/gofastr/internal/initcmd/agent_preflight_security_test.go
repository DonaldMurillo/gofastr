package initcmd

import (
	"os"
	"testing"
)

// init checks the host skill path before it writes anything: a .claude
// linked out of the project refuses the run and every existing file stays.
func TestInitChecksAgentPathsBeforeWrites(t *testing.T) {
	inPlaceDir(t, "preflight-app")
	originals := map[string]string{".env": "DATABASE_URL=file:keep.db\nJWT_SECRET=keep\n", "main.go": "package main\n", "AGENTS.md": "My instructions\n"}
	for name, body := range originals {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(t.TempDir(), ".claude"); err != nil {
		t.Fatal(err)
	}
	if code := runInitCode(t, ".", "--force", "--no-entity"); code != 1 {
		t.Fatalf("refused init exit = %d, want 1", code)
	}
	for name, want := range originals {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("refused init changed %s (%v)", name, err)
		}
	}
}
