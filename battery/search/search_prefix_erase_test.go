package search

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

func indexOwned(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "v1", Type: "note", Text: "diary draft", Owner: "earlier"},
		Document{ID: "v1", Type: "note", Text: "diary entry", Owner: "victim"},
		Document{ID: "b1", Type: "note", Text: "diary entry", Owner: "bystander"},
		Document{ID: "n1", Type: "page", Text: "diary help page"},
	)
}

func searchOwners(t *testing.T, b Backend, text string) []string {
	t.Helper()
	res := mustSearch(t, b, Query{Text: text})
	got := make([]string, len(res))
	for i, r := range res {
		got[i] = r.Document.ID + ":" + r.Document.Owner
	}
	slices.Sort(got)
	return got
}

func eraseVictim(t *testing.T, db *sql.DB, b Backend) {
	t.Helper()
	want := []string{"b1:bystander", "n1:", "v1:victim"}
	if got := searchOwners(t, b, "diary"); !slices.Equal(got, want) {
		t.Fatalf("before erase: hits %v, want %v", got, want)
	}
	if _, err := framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), "victim"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	want = []string{"b1:bystander", "n1:"}
	for _, q := range []string{"diary", "dia"} {
		if got := searchOwners(t, b, q); !slices.Equal(got, want) {
			t.Errorf("after erase, %q hits %v, want %v", q, got, want)
		}
	}
}

func TestEraseRemovesSQLiteDocuments(t *testing.T) {
	db := openSQLiteFTSDB(t)
	s := openSQLiteFTSTable(t, db, "notes_idx")
	indexOwned(t, s)
	eraseVictim(t, db, s)
	var main, prefix int
	if err := db.QueryRow(`SELECT count(*) FROM notes_idx`).Scan(&main); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notes_idx_prefix`).Scan(&prefix); err != nil {
		t.Fatal(err)
	}
	if main != 2 || prefix != 2 {
		t.Errorf("rows after erase: main %d, prefix %d; want 2,2", main, prefix)
	}
}

func TestEraseRemovesPostgresDocuments(t *testing.T) {
	db := openSearchPG(t)
	p := openPostgresSearch(t, db, PostgresConfig{Table: "notes_idx"})
	indexOwned(t, p)
	eraseVictim(t, db, p)
}

func TestSQLiteIndexAddsOwnerColumn(t *testing.T) {
	db := openSQLiteFTSDB(t)
	for _, stmt := range []string{
		`CREATE VIRTUAL TABLE notes_idx USING fts5(id UNINDEXED, type UNINDEXED, fields UNINDEXED, text, tokenize='porter unicode61')`,
		`CREATE VIRTUAL TABLE notes_idx_prefix USING fts5(text, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 0')`,
		`INSERT INTO notes_idx (id, type, fields, text) VALUES ('old', 'note', '{}', 'diary from before')`,
		`INSERT INTO notes_idx_prefix (rowid, text) SELECT rowid, text FROM notes_idx`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	s := openSQLiteFTSTable(t, db, "notes_idx")
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustIndex(t, s, Document{ID: "new", Type: "note", Text: "diary today", Owner: "victim"})
	for _, q := range []string{"diary", "dia"} {
		if got, want := searchOwners(t, s, q), []string{"new:victim", "old:"}; !slices.Equal(got, want) {
			t.Errorf("%q hits %v, want %v", q, got, want)
		}
	}
}

func TestPostgresIndexAddsOwnerColumn(t *testing.T) {
	db := openSearchPG(t)
	if _, err := db.Exec(`CREATE TABLE notes_idx (id TEXT PRIMARY KEY, type TEXT NOT NULL, text TEXT NOT NULL, fields JSONB, tsv TSVECTOR NOT NULL, tsv_prefix TSVECTOR)`); err != nil {
		t.Fatal(err)
	}
	p := openPostgresSearch(t, db, PostgresConfig{Table: "notes_idx"})
	if err := p.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustIndex(t, p, Document{ID: "new", Type: "note", Text: "diary today", Owner: "victim"})
	if got, want := searchOwners(t, p, "diary"), []string{"new:victim"}; !slices.Equal(got, want) {
		t.Errorf("hits %v, want %v", got, want)
	}
}

func TestEraseRemovesMemoryDocuments(t *testing.T) {
	m := NewMemory()
	indexOwned(t, m)
	eraseVictim(t, openSQLiteDB(t), m)
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mustIndex(t, m, Document{ID: "late", Type: "note", Text: "diary late", Owner: "victim"})
	if _, err := framework.NewApp(framework.WithDB(openSQLiteDB(t))).EraseUserData(context.Background(), "victim"); err != nil {
		t.Fatalf("EraseUserData after Close: %v", err)
	}
	if got := searchOwners(t, m, "late"); !slices.Equal(got, []string{"late:victim"}) {
		t.Errorf("erasure after Close reached closed index: %v", got)
	}
}

func TestBatteryStopClosesMemory(t *testing.T) {
	m := NewMemory()
	if err := NewBattery(m).OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	mustIndex(t, m, Document{ID: "d", Type: "note", Text: "diary", Owner: "victim"})
	if _, err := framework.NewApp(framework.WithDB(openSQLiteDB(t))).EraseUserData(context.Background(), "victim"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	if got := searchOwners(t, m, "diary"); !slices.Equal(got, []string{"d:victim"}) {
		t.Errorf("erasure after battery stop reached index: %v", got)
	}
}

var prefixCorpus = []Document{
	{ID: "1", Text: "pagination helpers"},
	{ID: "2", Text: "the cats are running"},
}

func assertEveryPrefixMatches(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b, prefixCorpus...)
	for _, tc := range []struct{ word, id string }{{"pagination", "1"}, {"running", "2"}} {
		for n := 3; n <= len(tc.word); n++ {
			assertSingleID(t, b, Query{Text: tc.word[:n]}, tc.id)
		}
	}
}

func TestSQLiteEveryPrefixMatches(t *testing.T) { assertEveryPrefixMatches(t, newSQLiteFTS(t)) }
func TestPostgresEveryPrefixMatches(t *testing.T) {
	assertEveryPrefixMatches(t, newSearchIndex(t, nil))
}

func assertPrefixWithOtherTerms(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Text: "pagination helpers"},
		Document{ID: "2", Text: "pagination internals"},
		Document{ID: "3", Text: "the load-balancer restarted"},
	)
	for q, want := range map[string]string{"helpers paginat": "1", "load-balance": "3"} {
		assertSingleID(t, b, Query{Text: q}, want)
	}
}

func TestSQLitePrefixWithOtherTerms(t *testing.T) { assertPrefixWithOtherTerms(t, newSQLiteFTS(t)) }
func TestPostgresPrefixWithOtherTerms(t *testing.T) {
	assertPrefixWithOtherTerms(t, newSearchIndex(t, nil))
}

func assertPrefixPastTermCap(t *testing.T, b Backend) {
	t.Helper()
	for i := range maxQueryTerms {
		mustIndex(t, b, Document{ID: fmt.Sprintf("n%03d", i), Type: "noise", Text: fmt.Sprintf("runnin%03d", i)})
	}
	mustIndex(t, b, Document{ID: "hit", Type: "doc", Text: "the cats are running"})
	for _, q := range []Query{{Text: "runnin"}, {Text: "runnin", Type: "doc"}} {
		ids := resultIDs(mustSearch(t, b, q))
		if !slices.Contains(ids, "hit") {
			t.Errorf("q=%q type=%q: %d hits, missing hit", q.Text, q.Type, len(ids))
		}
		if q.Type != "" && len(ids) != 1 {
			t.Errorf("q=%q type=%q: %d hits, want 1", q.Text, q.Type, len(ids))
		}
	}
}

func TestSQLitePrefixPastTermCap(t *testing.T)   { assertPrefixPastTermCap(t, newSQLiteFTS(t)) }
func TestPostgresPrefixPastTermCap(t *testing.T) { assertPrefixPastTermCap(t, newSearchIndex(t, nil)) }

func TestSQLitePrefixIndexFollowsDeletes(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx,
		Document{ID: "1", Text: "pagination helpers"},
		Document{ID: "1", Text: "other words"},
		Document{ID: "2", Text: "paginated list"},
	)
	if err := idx.Delete(context.Background(), "2"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := idx.db.QueryRow(`SELECT count(*) FROM ` + idx.quotedPrefix + ` WHERE ` + idx.quotedPrefix + ` MATCH '"pag"*'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("companion index kept %d rows", n)
	}
}

func TestSQLiteDropsOldPrefixVocab(t *testing.T) {
	idx := newSQLiteFTS(t)
	if _, err := idx.db.Exec(`CREATE VIRTUAL TABLE ` + idx.quotedVocab + ` USING fts5vocab(` + idx.quotedPrefix + `, 'row')`); err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := idx.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'search_documents_prefix_vocab'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("old vocabulary view survived EnsureSchema")
	}
}

func TestSQLitePrefixBackfillsOldTable(t *testing.T) {
	idx := newSQLiteFTS(t)
	if _, err := idx.db.Exec(`DROP TABLE ` + idx.quotedPrefix); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.db.Exec(`INSERT INTO `+idx.quotedTable+` (id, type, fields, text) VALUES ('1', '', '{}', ?)`, "pagination helpers"); err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertSingleID(t, idx, Query{Text: "paginat"}, "1")
}

func seedOldPGTable(t *testing.T, db *sql.DB, withPrefixCol bool, ids ...string) {
	t.Helper()
	ddl := `CREATE TABLE search_documents (id TEXT PRIMARY KEY, type TEXT NOT NULL, text TEXT NOT NULL, fields JSONB, tsv TSVECTOR NOT NULL)`
	if withPrefixCol {
		ddl = `CREATE TABLE search_documents (id TEXT PRIMARY KEY, type TEXT NOT NULL, text TEXT NOT NULL, fields JSONB, tsv TSVECTOR NOT NULL, tsv_prefix TSVECTOR)`
	}
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := db.Exec(`INSERT INTO search_documents (id, type, text, fields, tsv) VALUES ($1, '', 'pagination helpers', '{}', to_tsvector('english', 'pagination helpers'))`, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresPrefixBackfillsOldTable(t *testing.T) {
	db := openSearchPG(t)
	seedOldPGTable(t, db, false)
	if _, err := db.Exec(`INSERT INTO search_documents (id, type, text, fields, tsv) VALUES ('1', '', 'helpers', '{"title":"pagination"}', to_tsvector('english', 'helpers pagination'))`); err != nil {
		t.Fatal(err)
	}
	idx := openPostgresSearch(t, db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
	assertSingleID(t, idx, Query{Text: "paginat"}, "1")
}

func TestPostgresBackfillLeavesTableOpen(t *testing.T) {
	ctx, db := context.Background(), openSearchPG(t)
	seedOldPGTable(t, db, false, "1", "2", "3")
	idx, err := NewPostgres(db, PostgresConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func(n int) { prefixBackfillBatch = n }(prefixBackfillBatch)
	prefixBackfillBatch = 1
	batches := 0
	afterPrefixBatch = func(int64) {
		batches++
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := idx.Search(qctx, Query{Text: "pagination"}); err != nil {
			t.Errorf("search during backfill: %v", err)
		}
	}
	defer func() { afterPrefixBatch = nil }()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if batches < 3 {
		t.Errorf("backfill ran %d batches, want >= 3", batches)
	}
	batches = 0
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if batches != 0 {
		t.Errorf("second boot ran %d backfill batches, want 0", batches)
	}
	if res := mustSearch(t, idx, Query{Text: "paginat"}); len(res) != 3 {
		t.Fatalf("prefix hits = %d, want 3", len(res))
	}
}

func stealNextPrefixRow(t *testing.T, db, replica *sql.DB, commit *sync.WaitGroup) {
	var next string
	if err := db.QueryRow(`SELECT id FROM search_documents WHERE tsv_prefix IS NULL LIMIT 1`).Scan(&next); err != nil {
		t.Error(err)
		return
	}
	other, err := replica.Begin()
	if err != nil {
		t.Error(err)
		return
	}
	if _, err := other.Exec(`UPDATE search_documents SET tsv_prefix = to_tsvector('simple', text) WHERE id = $1`, next); err != nil {
		_ = other.Rollback()
		t.Error(err)
		return
	}
	commit.Go(func() {
		time.Sleep(300 * time.Millisecond)
		_ = other.Commit()
	})
}

func TestPostgresBackfillOutlastsLostBatch(t *testing.T) {
	ctx, db := context.Background(), openSearchPG(t)
	replica := pgtest.Replica(t, db)
	seedOldPGTable(t, db, true, "1", "2", "3")
	idx, err := NewPostgres(db, PostgresConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func(n int) { prefixBackfillBatch = n }(prefixBackfillBatch)
	prefixBackfillBatch = 1
	var filled []int64
	var commit sync.WaitGroup
	afterPrefixBatch = func(n int64) {
		filled = append(filled, n)
		if len(filled) == 1 {
			stealNextPrefixRow(t, db, replica, &commit)
		}
	}
	defer func() { afterPrefixBatch = nil }()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	commit.Wait()
	var unfilled int
	if err := db.QueryRow(`SELECT COUNT(*) FROM search_documents WHERE tsv_prefix IS NULL`).Scan(&unfilled); err != nil {
		t.Fatal(err)
	}
	if unfilled != 0 {
		t.Errorf("%d rows left unfilled (batches %v)", unfilled, filled)
	}
	if lost := slices.Index(filled, 0); lost < 0 || !slices.ContainsFunc(filled[lost:], func(n int64) bool { return n > 0 }) {
		t.Errorf("batches %v: no lost batch with rows left", filled)
	}
}

const oldReleaseUpsert = `INSERT INTO search_documents (id, type, text, fields, tsv)
VALUES ($1, '', $2, '{}', to_tsvector('english', $2))
ON CONFLICT (id) DO UPDATE SET type = EXCLUDED.type, text = EXCLUDED.text, fields = EXCLUDED.fields, tsv = EXCLUDED.tsv`

func TestPostgresPrefixTracksWeightedFields(t *testing.T) {
	first := newSearchIndex(t, nil)
	idx := openPostgresSearch(t, first.db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
	mustIndex(t, idx, Document{ID: "1", Text: "helpers", Fields: map[string]any{"title": "pagination"}})
	assertSingleID(t, idx, Query{Text: "paginat"}, "1")
}

func TestPostgresConcurrentTriggerSwap(t *testing.T) {
	ctx, first := context.Background(), newSearchIndex(t, nil)
	if _, err := first.db.Exec(`DROP FUNCTION search_documents_tsv_prefix() CASCADE`); err != nil {
		t.Fatal(err)
	}
	first.db.SetMaxOpenConns(8)
	first.db.SetMaxIdleConns(8)
	var warm sync.WaitGroup
	for range 6 {
		warm.Go(func() { _, _ = first.db.Exec(`SELECT pg_sleep(0.05)`) })
	}
	warm.Wait()
	start, errs := make(chan struct{}), make(chan error, 6)
	for range cap(errs) {
		go func() {
			<-start
			idx, err := NewPostgres(first.db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
			if err == nil {
				err = idx.ensurePrefixTrigger(ctx)
			}
			errs <- err
		}()
	}
	close(start)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestPostgresPrefixFollowsOldWriters(t *testing.T) {
	ctx, idx := context.Background(), newSearchIndex(t, nil)
	mustIndex(t, idx, Document{ID: "1", Text: "helpers"})
	for _, row := range []struct{ id, text string }{{"2", "pagination helpers"}, {"1", "the cats are running"}} {
		if _, err := idx.db.Exec(oldReleaseUpsert, row.id, row.text); err != nil {
			t.Fatal(err)
		}
	}
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ q, want string }{{"paginat", "2"}, {"helpe", "2"}, {"runnin", "1"}} {
		assertSingleID(t, idx, Query{Text: tc.q}, tc.want)
	}
}

func TestPostgresKeepsWordsOfOlderRows(t *testing.T) {
	ctx, idx := context.Background(), newSearchIndex(t, map[string]byte{"file": 'B'})
	doc := Document{ID: "1", Text: "mail admin@acme.test about load-balancer", Fields: map[string]any{"file": "src/app/pagination.tsx"}}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := idx.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE OR REPLACE FUNCTION search_documents_tsv_prefix() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	NEW.tsv_prefix := setweight(to_tsvector('simple'::regconfig, NEW.text), 'A')
		|| setweight(to_tsvector('simple'::regconfig, NEW.fields->>'file'), 'B');
	RETURN NEW;
END $$`)
	exec(`INSERT INTO search_documents (id, type, text, fields, tsv) VALUES ($1, '', $2, '{"file": "src/app/pagination.tsx"}',
		setweight(to_tsvector('english', $2), 'A') || setweight(to_tsvector('english', 'src/app/pagination.tsx'), 'B'))`, doc.ID, doc.Text)
	check := func(when string, want []string, queries ...string) {
		t.Helper()
		for _, q := range queries {
			assertMatches(t, idx, matchCase{when + " " + q, Query{Text: q}, want})
		}
	}
	found := []string{"mail", "admin", "adm", "src", "load-balancer", "load-bal", "balancer", "about mai"}
	missed := []string{"admin@acme.test", "acme", "pagination.tsx", "app paginat"}
	check("older build", []string{"1"}, found...)
	check("older build", []string{}, missed...)
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	check("after boot", []string{"1"}, found...)
	check("after boot", []string{}, missed...)
	mustIndex(t, idx, doc)
	check("indexed again", []string{"1"}, append(found, missed...)...)
}
