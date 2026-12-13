package ratelimit

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A client-chosen key a SQL store cannot hold (invalid UTF-8, a NUL) is
// digested before it reaches the store: Postgres answers such a bind with
// 22021, which the limiter reads as an outage and turns into a 429 for
// that client plus an outage warning. Each such key keeps its own bucket.
func TestStoreKeyUnstorableIsDigested(t *testing.T) {
	var seen []string
	store := recordingStore{allow: true, seen: &seen}
	rl := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour, Store: store, Scope: "api"})

	for _, key := range []string{"key-\xff", "key-\x00", "key-\xfe", "key-\xff"} {
		rl.Allow(key)
	}
	rl.Allow("ordinary-key")
	for _, k := range seen {
		if !utf8.ValidString(k) || strings.ContainsRune(k, 0) {
			t.Fatalf("store saw unstorable key %q", k)
		}
	}
	if seen[0] != seen[3] {
		t.Errorf("one key digested two ways: %q vs %q", seen[0], seen[3])
	}
	if seen[0] == seen[1] || seen[0] == seen[2] {
		t.Errorf("distinct unstorable keys share a bucket: %q", seen[:3])
	}
	if seen[4] != "api|ordinary-key" {
		t.Errorf("a storable key changed: %q", seen[4])
	}
}

func TestDigestNamespaceDoesNotAliasCallerKeys(t *testing.T) {
	for _, key := range []string{"key-\xff", "key-\x00", strings.Repeat("long", maxKeyLen)} {
		digest := foldKey(key)
		if digest == foldKey(digest) {
			t.Errorf("caller key %q aliases digest identity %q", key, digest)
		}
		limiter := NewLimiter(Config{MaxAttempts: 1, Window: time.Hour, BlockDuration: time.Hour})
		if allowed, _ := limiter.Allow(key); !allowed {
			t.Fatal("first attempt denied")
		}
		if allowed, _ := limiter.Allow(digest); !allowed {
			t.Error("a distinct caller's literal digest key shared the exhausted bucket")
		}
		if allowed, _ := limiter.Allow(key); allowed {
			t.Error("original caller's budget was not retained")
		}
	}
}

// StoreKey is the key a Limiter hands its Store, for a key stored as
// written and for one folded: a caller that erases a store's rows by key
// derives the key the limiter used.
func TestStoreKeyIsTheKeyTheStoreSees(t *testing.T) {
	var seen []string
	store := recordingStore{allow: true, seen: &seen}
	rl := NewLimiter(Config{MaxAttempts: 5, Window: time.Hour, BlockDuration: time.Hour, Store: store, Scope: "a|b%c"})
	keys := []string{"plain", strings.Repeat("long", maxKeyLen), "key-\xff"}
	for _, key := range keys {
		rl.Allow(key)
		if got, want := seen[len(seen)-1], StoreKey("a|b%c", key); got != want {
			t.Errorf("the store saw %q for %q, want StoreKey %q", got, key, want)
		}
	}
	if !strings.Contains(seen[1], "|sha256:") || seen[0] != "a%7Cb%25c|plain" {
		t.Errorf("StoreKey folded %q or left %q in the wrong form", keys[1], keys[0])
	}
}
