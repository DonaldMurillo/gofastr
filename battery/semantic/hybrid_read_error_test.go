package semantic

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

var chunkCols = []string{"id", "doc_id", "source", "text", "offset_start", "offset_end", "meta", "embedding", "owner"}

// mockedHybrid is an index whose vector leg finds nothing and whose keyword
// leg finds a full page.
func mockedHybrid(t *testing.T) (*index, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s, err := NewPgVector(db, PgVectorConfig{Dim: 2, Model: "test"})
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(`AS distance`).WillReturnRows(sqlmock.NewRows(append(chunkCols, "distance")))
	raw := sqlmock.NewRows([]string{"id", "score"})
	for i := range candidateWidth(1) {
		raw.AddRow(fmt.Sprintf("k%d", i), 1.0)
	}
	mock.ExpectQuery(`ts_rank`).WillReturnRows(raw)
	return &index{embedder: pickEmbedder{}, store: s, keyword: s.Keyword()}, mock
}

func TestHybridQueryReportsAFailedKeywordRead(t *testing.T) {
	lost := errors.New("connection lost while reading")
	lookup := func(m sqlmock.Sqlmock) *sqlmock.ExpectedQuery { return m.ExpectQuery(`WHERE id = ANY`) }
	noRows := func() *sqlmock.Rows { return sqlmock.NewRows(chunkCols) }
	for name, expect := range map[string]func(sqlmock.Sqlmock){
		"lookup refused": func(m sqlmock.Sqlmock) { lookup(m).WillReturnError(lost) },
		"row lost": func(m sqlmock.Sqlmock) {
			lookup(m).WillReturnRows(noRows().AddRow("k0", "d", "public", "needle", 0, 6, "{}", "[1,0]", "").RowError(0, lost))
		},
		"count refused": func(m sqlmock.Sqlmock) {
			lookup(m).WillReturnRows(noRows())
			m.ExpectQuery(`COUNT`).WillReturnError(lost)
		},
	} {
		t.Run(name, func(t *testing.T) {
			idx, mock := mockedHybrid(t)
			expect(mock)
			hits, err := idx.Query(context.Background(), Query{Text: "needle", K: 1, Hybrid: true, Filter: Filter{Source: "public"}})
			if !errors.Is(err, lost) {
				t.Errorf("Query = %v, %v; want the failed read", hits, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

// droppingKeyword takes the chunk table away once it has searched it.
type droppingKeyword struct {
	KeywordBackend
	s *PgVectorStore
}

func (k droppingKeyword) Search(ctx context.Context, text string, top int) ([]KeywordHit, error) {
	hits, err := k.KeywordBackend.Search(ctx, text, top)
	if err == nil {
		_, err = k.s.db.ExecContext(ctx, "DROP TABLE "+k.s.quotedTable)
	}
	return hits, err
}

func TestPgHybridQueryReportsAFailedLookup(t *testing.T) {
	ctx := context.Background()
	s := newPgStore(t, 2)
	idx, err := Open(Options{Embedder: pickEmbedder{}, Store: s, Keyword: droppingKeyword{s.Keyword(), s}})
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.Add(ctx, Document{ID: "target", Text: "filler needle"}); err != nil {
		t.Fatal(err)
	}
	if hits, err := idx.Query(ctx, Query{Text: "needle", K: 1, Hybrid: true}); err == nil {
		t.Errorf("Query = %v with no error, after the keyword hits could not be read", hits)
	}
}
