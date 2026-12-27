package webhook

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// beforeExecConnector opens dsn on drv and calls before ahead of every direct
// Exec, so a test can run another replica's writes between two statements.
type beforeExecConnector struct {
	drv    driver.Driver
	dsn    string
	before func(query string)
}

func (c beforeExecConnector) Driver() driver.Driver { return c.drv }

func (c beforeExecConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return beforeExecConn{Conn: conn, before: c.before}, nil
}

type beforeExecConn struct {
	driver.Conn
	before func(query string)
}

func (c beforeExecConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.before(q)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

// A duplicate that read a processed holder must commit that row only: if the
// key moves to a new in-flight claim before the commit lands, the new claim
// stays uncommitted, or its duplicates are acked before its enqueue succeeds.
func TestDuplicateCommitNeverSettlesANewerClaim(t *testing.T) {
	ctx := context.Background()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "fence.db")) + "?_busy_timeout=5000"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	peer, err := NewSQLInboundStore(db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	claim := func(id string) error {
		return peer.ClaimEnvelope(ctx, InboundEnvelope{ID: id, Source: "github", DedupeKey: "evt",
			Payload: []byte(`{}`), Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now})
	}
	if err := claim("old"); err != nil {
		t.Fatal(err)
	}
	// A replica from before dedupe_claimed_until settles without clearing it.
	if _, err := db.ExecContext(ctx, `UPDATE webhook_inbound SET status = 'processed' WHERE id = 'old'`); err != nil {
		t.Fatal(err)
	}

	moved := false
	raced := sql.OpenDB(beforeExecConnector{drv: db.Driver(), dsn: dsn, before: func(q string) {
		if moved || !strings.Contains(q, "SET dedupe_claimed_until = 0") {
			return
		}
		moved = true
		if _, err := db.ExecContext(ctx, `DELETE FROM webhook_inbound WHERE id = 'old'`); err != nil {
			t.Errorf("reap old holder: %v", err)
		}
		if err := claim("new"); err != nil {
			t.Errorf("claim moved key: %v", err)
		}
	}})
	defer raced.Close()
	store := &SQLInboundStore{db: raced, table: peer.table, dialect: peer.dialect}

	if _, err := store.classifyDedupeConflict(ctx, "github", "evt", now.UnixNano()); !errors.Is(err, ErrDuplicateDedupeKey) {
		t.Fatalf("classifyDedupeConflict = %v, want ErrDuplicateDedupeKey", err)
	}
	if !moved {
		t.Fatal("the key never moved between the read and the commit")
	}
	if seen, err := peer.SeenDedupeKey(ctx, "github", "evt"); err != nil || seen {
		t.Fatalf("SeenDedupeKey = %v, %v; the newer in-flight claim was committed before its enqueue", seen, err)
	}
}
