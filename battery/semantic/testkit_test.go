package semantic

import (
	"context"
	"testing"
)

func mustNoErr(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func mustNoErrf(tb testing.TB, err error, format string, args ...any) {
	tb.Helper()
	if err != nil {
		tb.Fatalf(format+": %v", append(args, err)...)
	}
}

func mustFail(tb testing.TB, err error, msg string) {
	tb.Helper()
	if err == nil {
		tb.Fatal(msg)
	}
}

func mustIf(tb testing.TB, bad bool, format string, args ...any) {
	tb.Helper()
	if bad {
		if len(args) == 0 {
			tb.Fatal(format)
		}
		tb.Fatalf(format, args...)
	}
}

func mustLogIf(tb testing.TB, bad bool, format string, args ...any) {
	tb.Helper()
	if bad {
		if len(args) == 0 {
			tb.Error(format)
		} else {
			tb.Errorf(format, args...)
		}
	}
}

func openTestIndex(tb testing.TB, opts Options) Index {
	tb.Helper()
	idx, err := Open(opts)
	mustNoErr(tb, err)
	tb.Cleanup(func() { _ = idx.Close() })
	return idx
}

func openStubIndex(tb testing.TB, dim int, docs ...Document) Index {
	tb.Helper()
	idx := openTestIndex(tb, Options{Embedder: NewStubEmbedder(dim)})
	if len(docs) > 0 {
		mustNoErr(tb, idx.Add(context.Background(), docs...))
	}
	return idx
}

func mustQueryHits(tb testing.TB, idx Index, q Query) []Hit {
	tb.Helper()
	hits, err := idx.Query(context.Background(), q)
	mustNoErr(tb, err)
	return hits
}

func hitDocIDs(hits []Hit) []string {
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.Chunk.DocID
	}
	return ids
}
