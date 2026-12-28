//go:build live

package semantic

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func liveEmbedder(t *testing.T) *OllamaEmbedder {
	t.Helper()
	e := NewOllamaEmbedder(OllamaConfig{BaseURL: os.Getenv("OLLAMA_URL"), Model: os.Getenv("OLLAMA_MODEL"), Timeout: 30 * time.Second})
	mustNoErrf(t, e.Probe(context.Background()), "live: ollama not reachable (run `make ollama-up` first)")
	return e
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func TestLive_OllamaProbe(t *testing.T) {
	e := liveEmbedder(t)
	t.Logf("model=%s dim=%d", e.Name(), e.Dim())
	mustIf(t, e.Dim() <= 0, "dim = %d after Probe", e.Dim())
}

func TestLive_SemanticSimilarity(t *testing.T) {
	e := liveEmbedder(t)
	vecs, err := e.Embed(context.Background(), []string{
		"how do I add authentication to my API", "what's the best way to require users to log in",
		"speed up repeated database queries", "memoize hot read results so the DB isn't hit twice",
		"the quokka is a small marsupial native to Australia",
	})
	mustNoErrf(t, err, "Embed")
	simAuth, simCache := cosine(vecs[0], vecs[1]), cosine(vecs[2], vecs[3])
	crossA, crossB := cosine(vecs[0], vecs[2]), cosine(vecs[1], vecs[4])
	t.Logf("auth=%.4f cache=%.4f auth↔cache=%.4f auth↔quokka=%.4f", simAuth, simCache, crossA, crossB)
	mustLogIf(t, simAuth < crossA+0.05, "auth paraphrase (%.4f) <= auth↔cache cross (%.4f) + 0.05", simAuth, crossA)
	mustLogIf(t, simCache < crossA+0.05, "cache paraphrase (%.4f) <= auth↔cache cross (%.4f) + 0.05", simCache, crossA)
	mustLogIf(t, simAuth < crossB+0.05, "auth paraphrase (%.4f) <= auth↔quokka cross (%.4f) + 0.05", simAuth, crossB)
	for _, v := range []float64{simAuth, simCache, crossA, crossB} {
		mustLogIf(t, v < -1.001 || v > 1.001, "cosine %.4f outside [-1, 1]", v)
	}
}

func assertLiveParaphraseHit(t *testing.T, idx Index, query, wantDoc string, hybrid bool, k int) {
	t.Helper()
	hits := mustQueryHits(t, idx, Query{Text: query, K: k, Hybrid: hybrid})
	mustIf(t, len(hits) == 0, "no hits")
	rank := slices.IndexFunc(hits, func(h Hit) bool { return h.Chunk.DocID == wantDoc })
	if rank == -1 {
		t.Errorf("expected doc %q not in top-%d\n  hits: %s", wantDoc, k, formatHits(hits))
		return
	}
	t.Logf("doc %q at rank %d (score=%.4f)", wantDoc, rank, hits[rank].Score)
}

func TestLive_IndexRetrievalParaphrase(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: liveEmbedder(t), Keyword: NewMemoryKeyword()})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "auth", Source: "battery/auth/doc.go", Text: "The auth battery offers session-based and JWT-based authentication, password hashing, and middleware that protects routes by extracting and validating credentials from incoming requests."},
		Document{ID: "cache", Source: "battery/cache/doc.go", Text: "The cache battery provides pluggable cache implementations: in-memory with TTL and a Redis backend, both fronted by the same Cache interface for HTTP response caching and ad-hoc reads."},
		Document{ID: "queue", Source: "battery/queue/doc.go", Text: "The queue battery is a simple in-process job queue for background work like sending emails, processing images, or fanning out webhooks."},
		Document{ID: "storage", Source: "battery/storage/doc.go", Text: "The storage battery handles file uploads to a local disk backend or S3-compatible object storage with multipart streaming."},
		Document{ID: "search", Source: "battery/search/doc.go", Text: "The search battery exposes a Backend interface with an in-memory keyword search suitable for small examples and tests."},
		Document{ID: "semantic", Source: "battery/semantic/doc.go", Text: "The semantic battery adds local semantic search: vector embeddings, hybrid keyword fusion, MMR diversity, and a Kiln agent context hook."},
	))
	for _, tc := range []struct {
		name, query, wantDoc string
		hybrid               bool
		k                    int
	}{
		{"vec: login → auth (top-3)", "how do I require users to log in", "auth", false, 3},
		{"vec: upload → storage (top-3)", "let users upload images to my backend", "storage", false, 3},
		{"vec: avoid recompute → cache (top-3)", "store database query results in memory to avoid hitting the database twice", "cache", false, 3},
		{"hybrid: cache battery → cache (top-2)", "configuring the cache battery for Redis", "cache", true, 2},
		{"hybrid: auth middleware → auth (top-2)", "the auth middleware for session credentials", "auth", true, 2},
		{"hybrid: file upload battery → storage (top-2)", "the storage battery for file upload", "storage", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) { assertLiveParaphraseHit(t, idx, tc.query, tc.wantDoc, tc.hybrid, tc.k) })
	}
}

func TestLive_MMRImprovesDiversityOnNearDuplicates(t *testing.T) {
	idx := openTestIndex(t, Options{Embedder: liveEmbedder(t)})
	mustNoErr(t, idx.Add(context.Background(),
		Document{ID: "auth1", Text: "GoFastr uses session middleware to authenticate users via cookies."},
		Document{ID: "auth2", Text: "GoFastr authenticates users with session cookies through middleware."},
		Document{ID: "auth3", Text: "User authentication in GoFastr is performed by session middleware reading cookies."},
		Document{ID: "cache1", Text: "GoFastr caches responses via the cache battery using TTL-bounded entries."},
	))
	plain := mustQueryHits(t, idx, Query{Text: "how do GoFastr users authenticate and cache", K: 3})
	mmrd := mustQueryHits(t, idx, Query{Text: "how do GoFastr users authenticate and cache", K: 3, MMRLambda: 0.5})
	t.Logf("plain top-3: %s\nmmr   top-3: %s", formatHits(plain), formatHits(mmrd))
	plainDistinct, mmrDistinct := distinctPrefixes(plain), distinctPrefixes(mmrd)
	mustLogIf(t, mmrDistinct < plainDistinct, "MMR distinct (%d) < plain (%d)", mmrDistinct, plainDistinct)
	mustLogIf(t, mmrDistinct < 2, "MMR top-3 distinct = %d, want >=2", mmrDistinct)
}

func distinctPrefixes(hits []Hit) int {
	seen := map[string]struct{}{}
	for _, h := range hits {
		prefix := strings.TrimRightFunc(h.Chunk.DocID, func(r rune) bool { return r < 'a' || r > 'z' })
		seen[prefix] = struct{}{}
	}
	return len(seen)
}

func TestLive_PersistenceSurvivesProcessRestart(t *testing.T) {
	ctx, dir, e := context.Background(), t.TempDir(), liveEmbedder(t)
	idx, err := Open(Options{Embedder: e, Path: dir})
	mustNoErr(t, err)
	mustNoErr(t, idx.Add(ctx, Document{ID: "auth", Text: "session-based authentication with cookies"}))
	mustNoErr(t, idx.Snapshot())
	mustNoErr(t, idx.Close())
	_, err = os.Stat(filepath.Join(dir, "store.snap"))
	mustNoErrf(t, err, "snapshot missing")

	e2 := NewOllamaEmbedder(OllamaConfig{BaseURL: os.Getenv("OLLAMA_URL"), Model: os.Getenv("OLLAMA_MODEL"), Dim: e.Dim()})
	idx2 := openTestIndex(t, Options{Embedder: e2, Path: dir})
	mustIf(t, idx2.Stats().Docs != 1, "after reopen Docs = %d, want 1", idx2.Stats().Docs)
	hits := mustQueryHits(t, idx2, Query{Text: "how do users log in", K: 1})
	mustIf(t, len(hits) == 0 || hits[0].Chunk.DocID != "auth", "paraphrase query lost retrieval: %s", formatHits(hits))
}

func TestLive_WatcherFeedsRealEmbedder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "auth.md"), "# Auth\nThe auth battery lets users log in with sessions.")
	mustWrite(t, filepath.Join(dir, "cache.md"), "# Cache\nThe cache battery memoises hot reads.")
	idx := openTestIndex(t, Options{Embedder: liveEmbedder(t), Keyword: NewMemoryKeyword()})
	mustNoErr(t, NewWatcher(idx, WatchOptions{IncludeExts: []string{".md"}, PollInterval: -1}).ScanOnce(ctx, dir))
	mustIf(t, idx.Stats().Docs != 2, "Docs after scan = %d, want 2", idx.Stats().Docs)
	hits, err := idx.Query(ctx, Query{Text: "users authenticate to my application", K: 1, Hybrid: true})
	mustNoErr(t, err)
	mustIf(t, len(hits) == 0 || hits[0].Chunk.Source == "", "no hits: %s", formatHits(hits))
	t.Logf("top live hit: %s (score=%.4f)", hits[0].Chunk.Source, hits[0].Score)
}

func formatHits(hits []Hit) string {
	parts := make([]string, len(hits))
	for i, h := range hits {
		parts[i] = fmt.Sprintf("%s:%.4f", h.Chunk.DocID, h.Score)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
