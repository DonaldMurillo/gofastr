package migrate

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// MigrationFileOptions configures GenerateMigrationFile.
type MigrationFileOptions struct {
	// MigrationsDir is the directory the versioned .sql files are written to.
	MigrationsDir string
	// SnapshotPath is the snapshot diffed against and updated; empty means
	// <MigrationsDir>/schema.snapshot.json.
	SnapshotPath string
	// Dialect controls the emitted SQL types (SQLite vs Postgres).
	Dialect Dialect
	// Group stamps a "-- +migrate Group <name>" directive into the file;
	// empty is the default group.
	Group string
	// ByHand names tables that a hand-written migration makes what plan declares
	// (or drops): the snapshot records that, and the generated file skips them.
	ByHand []string
}

// GenerateMigrationFile diffs plan against the snapshot at
// opts.SnapshotPath, writes the next NNNN_name.sql migration into
// opts.MigrationsDir and updates the snapshot. It returns the written path;
// an empty path with a nil error means the schema is current, or that only the
// snapshot was written, for opts.ByHand or because the last committed migration
// already holds this delta. An invalid opts.Group is refused before anything is written.
func GenerateMigrationFile(plan Plan, name string, opts MigrationFileOptions) (string, error) {
	rep, err := GenerateMigrationReport(plan, name, opts)
	return rep.Path, err
}

// GenerateMigrationReport writes the next versioned migration file like
// GenerateMigrationFile and reports its path, destructive drops and whether
// it includes a Down section.
func GenerateMigrationReport(plan Plan, name string, opts MigrationFileOptions) (MigrationReport, error) {
	snapPath, up, down, next, err := planNextMigration(plan, opts)
	if err != nil {
		return MigrationReport{}, err
	}
	if up == "" && len(opts.ByHand) == 0 {
		return MigrationReport{}, nil // schema is up to date
	}
	if err := os.MkdirAll(opts.MigrationsDir, 0o755); err != nil {
		return MigrationReport{}, fmt.Errorf("create %s: %w", opts.MigrationsDir, err)
	}
	if up == "" {
		return MigrationReport{}, SaveSnapshot(snapPath, next)
	}
	if repaired, err := reconcileLastCommitted(opts.MigrationsDir, snapPath, up, down, next); err != nil || repaired {
		return MigrationReport{}, err
	}
	version := nextMigrationVersion(opts.MigrationsDir)
	slug := sanitizeMigrationName(name)
	filename := fmt.Sprintf("%04d_%s.sql", version, slug)
	path := filepath.Join(opts.MigrationsDir, filename)
	content, err := renderMigrationContent(version, slug, up, down, opts.Group)
	if err != nil {
		return MigrationReport{}, err
	}
	if afterVersionScan != nil {
		afterVersionScan(opts.MigrationsDir, filename)
	}
	if err := writeMigrationFile(opts.MigrationsDir, filename, path, content); err != nil {
		return MigrationReport{}, err
	}
	if err := SaveSnapshot(snapPath, next); err != nil {
		return MigrationReport{}, fmt.Errorf("snapshot update failed (migration written): %w", err)
	}
	return MigrationReport{Path: path, Drops: DestructiveDrops(content), Reversible: strings.TrimSpace(down) != ""}, nil
}

func planNextMigration(plan Plan, opts MigrationFileOptions) (snapPath, up, down string, next SchemaSnapshot, err error) {
	if opts.Group != "" {
		if err := coremig.ValidateGroupName(opts.Group); err != nil {
			return "", "", "", SchemaSnapshot{}, err
		}
	}
	snapPath = cmp.Or(opts.SnapshotPath, filepath.Join(opts.MigrationsDir, "schema.snapshot.json"))
	prev, err := LoadSnapshot(snapPath)
	if err != nil {
		return "", "", "", SchemaSnapshot{}, fmt.Errorf("read snapshot %s: %w", snapPath, err)
	}
	if err := prev.takeByHand(plan, opts.Dialect, opts.ByHand); err != nil {
		return "", "", "", SchemaSnapshot{}, fmt.Errorf("generate: %w", err)
	}
	up, down, next, err = GeneratePlan(plan, prev, opts.Dialect)
	if err != nil {
		return "", "", "", SchemaSnapshot{}, fmt.Errorf("generate: %w", err)
	}
	return snapPath, up, down, next, nil
}

func reconcileLastCommitted(dir, snapPath, up, down string, next SchemaSnapshot) (bool, error) {
	lastUp, lastDown, ok := lastCommittedSections(dir)
	if !ok || strings.TrimSpace(lastUp) != strings.TrimSpace(up) || strings.TrimSpace(lastDown) != strings.TrimSpace(down) {
		return false, nil
	}
	if err := atomicfile.SyncDir(dir); err != nil {
		return false, fmt.Errorf("sync migrations before snapshot repair: %w", err)
	}
	if err := SaveSnapshot(snapPath, next); err != nil {
		return false, fmt.Errorf("snapshot repair failed (migration already committed): %w", err)
	}
	return true, nil
}

func renderMigrationContent(version uint64, slug, up, down, group string) (string, error) {
	content, err := RenderMigrationFileChecked(version, slug, up, down)
	if err != nil || group == "" {
		return content, err
	}
	stamped := strings.Replace(content, "-- +migrate Up\n", "-- +migrate Group "+group+"\n-- +migrate Up\n", 1)
	if stamped == content {
		return "", fmt.Errorf("could not stamp group %q: no -- +migrate Up directive in the rendered migration", group)
	}
	return stamped, nil
}

func writeMigrationFile(dir, filename, path, content string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer root.Close()
	temporary := ".gofastr-migration-" + rand.Text() + ".tmp"
	w, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer root.Remove(temporary)
	if _, err := w.Write([]byte(content)); err != nil {
		w.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := w.Sync(); err != nil {
		w.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := root.Link(temporary, filename); err != nil {
		return fmt.Errorf("publish %s: %w", path, err)
	}
	if err := root.Remove(temporary); err != nil {
		return fmt.Errorf("remove migration temporary file: %w", err)
	}
	if err := atomicfile.SyncDir(dir); err != nil {
		return fmt.Errorf("sync migrations before snapshot update: %w", err)
	}
	return nil
}

// afterVersionScan is a test seam run between choosing the filename and
// creating the file.
var afterVersionScan func(dir, filename string)

func fileVersion(e os.DirEntry) (uint64, bool) {
	name := e.Name()
	if e.IsDir() || !strings.HasSuffix(name, ".sql") {
		return 0, false
	}
	rest := strings.TrimLeft(name, "0123456789")
	v, err := strconv.ParseUint(name[:len(name)-len(rest)], 10, 64)
	return v, err == nil
}

func latestMigrationFile(dir string) (best uint64, bestName string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, ""
	}
	for _, e := range entries {
		if v, ok := fileVersion(e); ok && (v > best || (v == best && (bestName == "" || e.Name() > bestName))) {
			best, bestName = v, e.Name()
		}
	}
	return best, bestName
}

func nextMigrationVersion(dir string) uint64 {
	v, _ := latestMigrationFile(dir)
	return v + 1
}

func lastCommittedSections(dir string) (up, down string, ok bool) {
	_, bestName := latestMigrationFile(dir)
	if bestName == "" {
		return "", "", false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", "", false
	}
	defer root.Close()
	data, err := root.ReadFile(bestName)
	if err != nil {
		return "", "", false
	}
	return parseMigrationSections(string(data))
}

func parseMigrationSections(content string) (up, down string, ok bool) {
	if !strings.Contains(content, "-- +migrate Up") {
		return "", "", false
	}
	var cur *string
	for ln := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimSpace(ln)
		if strings.HasPrefix(trimmed, "-- +migrate") {
			switch trimmed {
			case "-- +migrate Up":
				cur = &up
			case "-- +migrate Down":
				cur = &down
			default:
				cur = nil
			}
			continue
		}
		if cur != nil {
			*cur += ln + "\n"
		}
	}
	return up, down, true
}

func sanitizeMigrationName(name string) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastUnderscore = false
		} else if !lastUnderscore {
			b.WriteByte('_')
			lastUnderscore = true
		}
	}
	return cmp.Or(strings.Trim(b.String(), "_"), "migration")
}
