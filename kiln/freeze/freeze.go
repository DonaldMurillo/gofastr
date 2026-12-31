// Package freeze graduates a Kiln world into gofastr.yml and world.json artifacts.
package freeze

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Freeze writes gofastr.yml and world.json for w under dir.
func Freeze(w *world.World, dir string) error {
	if w == nil {
		return errors.New("freeze: nil world")
	}
	if dir == "" {
		return errors.New("freeze: empty dir")
	}
	spec, err := AppSpecYAML(w)
	if err != nil {
		return fmt.Errorf("freeze: app spec: %w", err)
	}
	//gofastr:allow(worldreadable) graduated project directory holds committed gofastr.yml; world.json stays 0600
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("freeze: mkdir: %w", err)
	}
	//gofastr:allow(worldreadable) gofastr.yml is a non-secret app-spec file readable by team tooling
	if err := atomicfile.WriteFile(filepath.Join(dir, "gofastr.yml"), spec, func(f *os.File) error { return f.Chmod(0o644) }); err != nil {
		return fmt.Errorf("freeze: app spec: %w", err)
	}
	if err := writeWorldSnapshot(w, dir); err != nil {
		return fmt.Errorf("freeze: world snapshot: %w", err)
	}
	return nil
}

func writeWorldSnapshot(w *world.World, dir string) error {
	snapshot := *w
	snapshot.App.Auth.JWTSecret = envRef(w.App.Auth.JWTSecret, "JWT_SECRET")
	snapshot.App.Admin.SeedPassword = envRef(w.App.Admin.SeedPassword, "ADMIN_SEED_PASSWORD")
	snapshot.App.DBURL = dbURLRef(w.App.DBURL)
	w = &snapshot
	buf, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "world.json")
	if err := fileperm.WriteOwnerOnly(path, append(buf, '\n')); err != nil {
		return err
	}
	return fileperm.Restrict(path, false)
}
