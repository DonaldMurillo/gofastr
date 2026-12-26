package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

// passkeyCapContract: the per-user cap holds when registrations race.
// The handler counted and then stored, so two registrations with one
// slot left both counted under the cap and both stored. The racers take
// turns across stores, which all name one table.
func passkeyCapContract(t *testing.T, strict bool, stores ...PasskeyStore) {
	t.Helper()
	s := stores[0]
	ctx := context.Background()
	const max = 2
	at := time.Unix(1_700_000_000, 0).UTC()
	cred := func(id string) PasskeyCredential {
		return PasskeyCredential{ID: []byte(id), UserID: "capped", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: at}
	}
	if err := s.AddPasskey(ctx, cred("first"), max); err != nil {
		t.Fatalf("first: %v", err)
	}
	const racers = 8
	errs := make([]error, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range racers {
		wg.Go(func() {
			<-start
			errs[i] = stores[i%len(stores)].AddPasskey(ctx, cred("race-"+strconv.Itoa(i)), max)
		})
	}
	close(start)
	wg.Wait()
	stored := 0
	for _, err := range errs {
		switch {
		case err == nil:
			stored++
		case strict && !errors.Is(err, ErrPasskeyLimit):
			t.Errorf("a refused racer got %v, want ErrPasskeyLimit", err)
		}
	}
	list, err := s.ListPasskeys(ctx, "capped")
	if err != nil {
		t.Fatal(err)
	}
	if stored != 1 || len(list) != max {
		t.Fatalf("%d racers stored and the user holds %d passkeys, want 1 and %d", stored, len(list), max)
	}
	if err := s.AddPasskey(ctx, cred("late"), max); !errors.Is(err, ErrPasskeyLimit) {
		t.Fatalf("add at the cap: %v, want ErrPasskeyLimit", err)
	}
	keepLastContract(t, strict, stores...)
	// The cap is per user.
	other := cred("other")
	other.UserID = "uncapped"
	if err := s.AddPasskey(ctx, other, max); err != nil {
		t.Fatalf("another user's add: %v", err)
	}
}

// keepLastContract: however many deletes of a user's passkeys race, one stays.
func keepLastContract(t *testing.T, strict bool, stores ...PasskeyStore) {
	t.Helper()
	ctx, s := context.Background(), stores[0]
	keepOne(t, s)
	const held = 8
	for i := range held {
		if err := s.AddPasskey(ctx, PasskeyCredential{ID: []byte("keep-" + strconv.Itoa(i)), UserID: "keeper", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Unix(1_700_000_000, 0)}, held); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	start, errs := make(chan struct{}), make([]error, held)
	for i := range held {
		wg.Go(func() {
			<-start
			_, errs[i] = stores[i%len(stores)].(PasskeyLastKeeper).DeletePasskeyButLast(ctx, "keeper", []byte("keep-"+strconv.Itoa(i)))
		})
	}
	close(start)
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if err != nil {
			refused++
			if strict && !errors.Is(err, ErrPasskeyLast) {
				t.Errorf("a refused delete got %v, want ErrPasskeyLast", err)
			}
		}
	}
	if list, err := s.ListPasskeys(ctx, "keeper"); err != nil || len(list) != refused || len(list) == 0 || strict && len(list) != 1 {
		t.Fatalf("%d passkeys left after racing deletes, %d refused: %v", len(list), refused, err)
	}
}

// keepOne: only the owner deletes, and only while another passkey stays.
func keepOne(t *testing.T, s PasskeyStore) {
	t.Helper()
	ctx, keeper := context.Background(), s.(PasskeyLastKeeper)
	for _, id := range []string{"one", "two"} {
		if err := s.AddPasskey(ctx, PasskeyCredential{ID: []byte(id), UserID: "pair", PublicKey: []byte{1}, Algorithm: coseAlgES256, CreatedAt: time.Unix(1_700_000_000, 0)}, 2); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		user, id string
		gone     bool
		err      error
	}{{"stranger", "one", false, nil}, {"pair", "none", false, nil}, {"pair", "one", true, nil}, {"pair", "two", false, ErrPasskeyLast}} {
		if gone, err := keeper.DeletePasskeyButLast(ctx, c.user, []byte(c.id)); gone != c.gone || !errors.Is(err, c.err) {
			t.Errorf("%s deleting %s: %v %v, want %v %v", c.user, c.id, gone, err, c.gone, c.err)
		}
	}
}

func TestMemoryPasskeyCapUnderRace(t *testing.T) {
	passkeyCapContract(t, true, NewMemoryPasskeyStore())
}

// A file database with several connections, so the racers really do
// overlap. SQLite lets one writer through at a time; a racer that lost
// the write lock may answer busy rather than the limit, and none stores.
func TestSQLitePasskeyCapUnderRace(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "pk.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	passkeyCapContract(t, false, sqlPasskeyStore(t, db))
}

// pgCapPool is a pool of its own: openPGForBattery pins one connection,
// where the racers would never overlap. Every connection is dialled
// first and runs setup: on a cold pool the first racer commits while the
// others are still connecting, and none overlap.
func pgCapPool(t *testing.T, setup ...string) (*sql.DB, string) {
	t.Helper()
	dsn, _, err := pgtest.ResolveEnv()
	if err != nil {
		t.Skip("TEST_POSTGRES_DSN not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open pg: %v", err)
	}
	const conns = 10
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	t.Cleanup(func() { _ = db.Close() })
	var held []*sql.Conn
	for range conns {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range setup {
			if _, err := c.ExecContext(context.Background(), stmt); err != nil {
				t.Fatal(err)
			}
		}
		held = append(held, c)
	}
	for _, c := range held {
		_ = c.Close()
	}
	table := fmt.Sprintf("pk_cap_%d", time.Now().UnixNano())
	s, err := NewSQLPasskeyStore(db, table)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP TABLE IF EXISTS " + table) })
	return db, table
}

func pgCapStore(t *testing.T, db *sql.DB, table string) PasskeyStore {
	t.Helper()
	s, err := NewSQLPasskeyStore(db, table)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPostgresPasskeyCapUnderRace(t *testing.T) {
	db, table := pgCapPool(t)
	passkeyCapContract(t, true, pgCapStore(t, db, table))
}

// Under a REPEATABLE READ default the lock statement fixed the snapshot
// before it waited, so the count missed the insert it had waited for.
func TestPostgresPasskeyCapRepeatableRead(t *testing.T) {
	db, table := pgCapPool(t, "SET SESSION CHARACTERISTICS AS TRANSACTION ISOLATION LEVEL REPEATABLE READ")
	passkeyCapContract(t, true, pgCapStore(t, db, table))
}

// Two spellings of one table took two different locks.
func TestPostgresPasskeyCapTableSpellings(t *testing.T) {
	db, table := pgCapPool(t)
	passkeyCapContract(t, true, pgCapStore(t, db, table), pgCapStore(t, db, "public."+table))
}
