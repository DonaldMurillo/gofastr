// Package db owns Kiln's per-session ephemeral SQLite lifecycle and schema convergence.
package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

var (
	pathRegistryMu sync.RWMutex
	pathRegistry   = map[*sql.DB]string{}
)

// EphemeralSQLite opens a fresh temp SQLite database and returns an idempotent cleanup func.
func EphemeralSQLite(prefix string) (*sql.DB, func(), error) {
	if prefix == "" {
		prefix = "kiln"
	}
	dir, err := os.MkdirTemp("", prefix+"-*")
	if err != nil {
		return nil, nil, fmt.Errorf("kiln/db: mkdir: %w", err)
	}
	path := filepath.Join(dir, "session.db")
	if err := fileperm.SeedOwnerOnly(path); err != nil {
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("kiln/db: seed: %w", err)
	}
	d, err := sql.Open("sqlite3", path)
	if err != nil {
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("kiln/db: open: %w", err)
	}
	if err := d.Ping(); err != nil {
		d.Close()
		os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("kiln/db: ping: %w", err)
	}

	pathRegistryMu.Lock()
	pathRegistry[d] = path
	pathRegistryMu.Unlock()

	once := sync.Once{}
	cleanup := func() {
		once.Do(func() {
			d.Close()
			os.RemoveAll(dir)
			pathRegistryMu.Lock()
			delete(pathRegistry, d)
			pathRegistryMu.Unlock()
		})
	}
	return d, cleanup, nil
}

// PathFor returns the temp file path for an EphemeralSQLite database, or "".
func PathFor(d *sql.DB) string {
	pathRegistryMu.RLock()
	defer pathRegistryMu.RUnlock()
	return pathRegistry[d]
}
