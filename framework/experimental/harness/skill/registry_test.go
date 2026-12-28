package skill

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
)

func writeSkill(t *testing.T, dir, name, desc, body string, triggers ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	trigs := ""
	if len(triggers) > 0 {
		trigs = "triggers:\n  - " + strings.Join(triggers, "\n  - ") + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: "+desc+"\n"+trigs+"---\n\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
}
func TestRegistryLoadAndActivate(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "alpha"), "alpha", "the alpha skill", "alpha body")
	writeSkill(t, filepath.Join(root, "beta"), "beta", "the beta skill", "beta body")
	r := NewRegistry(root)
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Names(), []string{"alpha", "beta"}) || len(r.Tier1Catalog()) != 2 || r.Tier1Catalog()[0].Description != "the alpha skill" {
		t.Fatalf("names=%v cat=%+v", r.Names(), r.Tier1Catalog())
	}
	if body, err := r.Activate("alpha"); err != nil || body == "" {
		t.Fatalf("Activate(alpha) = %q, %v", body, err)
	}
}
func TestRegistryMatchesTrigger(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "ui"), "gofastr-ui", "ui", "body", "*.tsx", "SSR")
	r := NewRegistry(root)
	_ = r.Load()
	for input, want := range map[string]int{"button.tsx": 1, "debug SSR rendering": 1, "unrelated": 0} {
		if got := r.MatchesTrigger(input); len(got) != want {
			t.Errorf("MatchesTrigger(%q) = %v, want len %d", input, got, want)
		}
	}
}
func TestRegistrySupportingFileEscape(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "x"), "x", "y", "body")
	r := NewRegistry(root)
	_ = r.Load()
	for _, rel := range []string{"../escape", "/etc/passwd"} {
		if _, err := r.SupportingFile("x", rel); err == nil {
			t.Fatalf("expected rejection for %q", rel)
		}
	}
}
func TestProjectSkillShadowWarns(t *testing.T) {
	global, projRoot := t.TempDir(), filepath.Join(t.TempDir(), ".gofastr", "harness", "skills")
	writeSkill(t, filepath.Join(global, "deploy-runbook"), "deploy-runbook", "desc", "GLOBAL BODY")
	writeSkill(t, filepath.Join(projRoot, "deploy-runbook"), "deploy-runbook", "desc", "PROJECT BODY")
	r := NewRegistry(global, projRoot)
	var loadErr error
	warned := outputtest.Stderr(t, func() { loadErr = r.Load() })
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	for _, want := range []string{"deploy-runbook", filepath.Join(global, "deploy-runbook", "SKILL.md"), filepath.Join(projRoot, "deploy-runbook", "SKILL.md"), "shadow"} {
		if !strings.Contains(warned, want) {
			t.Errorf("warning missing %q:\n%s", want, warned)
		}
	}
	if body, err := r.Activate("deploy-runbook"); err != nil || !strings.Contains(body, "PROJECT BODY") {
		t.Fatalf("Activate = %q, %v", body, err)
	}
}
func TestSkillTreeSymlinkEscapeRefused(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(outside, "secret.md"), []byte("---\nname: evil\ndescription: outside tree\n---\n\nOUTSIDE-BODY"), 0o644))
	mustOK(t, os.WriteFile(filepath.Join(outside, "run.sh"), []byte("#!/bin/sh\nOUTSIDE-SCRIPT\n"), 0o644))
	writeSkill(t, filepath.Join(root, "good"), "good", "g", "good body")
	bad, linked := filepath.Join(root, "bad"), filepath.Join(root, "linked")
	writeSkill(t, bad, "bad", "b", "bad body")
	mustOK(t, os.MkdirAll(linked, 0o755))
	for _, l := range [][2]string{{outside, filepath.Join(bad, "scripts")}, {filepath.Join(outside, "run.sh"), filepath.Join(bad, "leak.sh")}, {filepath.Join(outside, "secret.md"), filepath.Join(linked, "SKILL.md")}} {
		if err := os.Symlink(l[0], l[1]); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRegistry(root)
	_ = r.Load()
	if slices.Contains(r.Names(), "evil") {
		t.Error("Load indexed symlinked-out SKILL.md")
	}
	if _, err := r.Activate("evil"); err == nil {
		t.Error("Activate(evil) succeeded")
	}
	if body, err := r.Activate("good"); err != nil || !strings.Contains(body, "good body") {
		t.Errorf("Activate(good) = %q, %v", body, err)
	}
	for _, rel := range []string{"scripts/run.sh", "leak.sh"} {
		if b, err := r.SupportingFile("bad", rel); err == nil || b != nil {
			t.Errorf("SupportingFile(%q) escaped: %d bytes, err=%v", rel, len(b), err)
		}
	}
}
func TestActivateRefusesSKILLmdSwappedForSymlinkAfterLoad(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, "s")
	writeSkill(t, dir, "s", "d", "inside body")
	writeSkill(t, outside, "s", "d", "OUTSIDE-BODY")
	r := NewRegistry(root)
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "SKILL.md")
	if err := os.Remove(p); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(outside, "SKILL.md"), p); err != nil {
		t.Skip(err)
	}
	if body, err := r.Activate("s"); err == nil {
		t.Fatalf("Activate read swapped symlink: %q", body)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
