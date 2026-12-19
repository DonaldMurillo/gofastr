package initcmd

import (
	"os"
	"path/filepath"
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

// AGENTS.md or CLAUDE.md linked out of the project refuses `init . --force`
// before any scaffold file is written, so the run never half-clobbers it.
func TestInitChecksAgentsAndClaudeBeforeWrites(t *testing.T) {
	for _, linked := range []string{"AGENTS.md", "CLAUDE.md"} {
		t.Run(linked, func(t *testing.T) { initRefusesLinkedOut(t, linked) })
	}
}

func initRefusesLinkedOut(t *testing.T, linked string) {
	inPlaceDir(t, "preflight-app")
	originals := map[string]string{".env": "DATABASE_URL=file:keep.db\nJWT_SECRET=keep\n", "main.go": "package main\n"}
	for name, body := range originals {
		if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	victim := filepath.Join(t.TempDir(), "victim.md")
	if err := os.WriteFile(victim, []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, linked); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if code := runInitCode(t, ".", "--force", "--no-entity"); code != 1 {
		t.Fatalf("refused init exit = %d, want 1", code)
	}
	for name, want := range originals {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("refused init changed %s (%v)", name, err)
		}
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != "outside\n" {
		t.Errorf("init wrote through %s to a file outside the project (%v)", linked, err)
	}
}

// barebones writes no host skill, so a .claude linked out does not stop it.
func TestInitBarebonesSkipsSkillPreflight(t *testing.T) {
	inPlaceDir(t, "barebones-app")
	out := t.TempDir()
	if err := os.Symlink(out, ".claude"); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if code := runInitCode(t, ".", "--template=barebones"); code != -1 {
		t.Fatalf("barebones init with .claude linked out exited %d", code)
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("barebones init wrote into the linked .claude: %v", ents)
	}
}
