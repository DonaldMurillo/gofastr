package webhook

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestSQLStore_RefusesPlaintextWithoutOptIn(t *testing.T) {
	if _, err := NewSQLStore(sqltest.OpenMemory(t)); err == nil {
		t.Error("NewSQLStore succeeded without codec or plaintext opt-in")
	}
}

func TestSQLStore_SubscriberRoundTrip(t *testing.T) {
	_, s := openSQLStore(t)
	ctx := context.Background()
	sub := Subscriber{ID: "sub-1", URL: "https://example.com/hook", Secret: "topsecret", Events: []string{"orders.*"}, Active: true, Created: time.Now().Truncate(time.Second)}
	mustOK(t, s.AddSubscriber(ctx, sub))
	got, err := s.GetSubscriber(ctx, "sub-1")
	if err != nil || got == nil || got.URL != sub.URL || got.Secret != sub.Secret || !got.Active || !slices.Equal(got.Events, sub.Events) {
		t.Fatalf("roundtrip mismatch: %+v, %v", got, err)
	}
}

func TestSQLStore_SubscriberListAndDelete(t *testing.T) {
	_, s := openSQLStore(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c"} {
		_ = s.AddSubscriber(ctx, Subscriber{ID: id, URL: "u", Secret: "s", Active: true, Created: time.Now()})
	}
	if list, _ := s.ListSubscribers(ctx); len(list) != 3 {
		t.Fatalf("list: got %d", len(list))
	}
	_ = s.DeleteSubscriber(ctx, "b")
	if list, _ := s.ListSubscribers(ctx); !slices.Equal(subscriberIDs(list), []string{"a", "c"}) {
		t.Fatalf("list after delete: %+v", list)
	}
}

func TestSQLStore_DeliveryDueQuery(t *testing.T) {
	_, s := openSQLStore(t)
	ctx, now := context.Background(), time.Now()
	for _, d := range []Delivery{
		{ID: "ready", SubscriberID: "x", Event: "e", Payload: []byte("{}"), Status: StatusPending, NextAttemptAt: now.Add(-time.Second), CreatedAt: now, UpdatedAt: now},
		{ID: "later", SubscriberID: "x", Event: "e", Payload: []byte("{}"), Status: StatusPending, NextAttemptAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now},
		{ID: "success", SubscriberID: "x", Event: "e", Payload: []byte("{}"), Status: StatusSuccess, CreatedAt: now, UpdatedAt: now},
	} {
		mustOK(t, s.AddDelivery(ctx, d))
	}
	due, err := s.DueDeliveries(ctx, now, 10)
	if err != nil || len(due) != 1 || due[0].ID != "ready" {
		t.Fatalf("due = %+v, %v", due, err)
	}
}

func TestSQLStore_DeliveryUpdateRoundTrip(t *testing.T) {
	_, s := openSQLStore(t)
	ctx, now := context.Background(), time.Now().Truncate(time.Second)
	d := pendingDelivery("d1", now)
	mustOK(t, s.AddDelivery(ctx, d))
	first := claimOne(t, s, now)
	second := claimOne(t, s, now.Add(2*time.Minute))
	if first.Attempts != 1 || second.Attempts != 2 {
		t.Fatalf("claim attempts = %d, %d; want 1, 2", first.Attempts, second.Attempts)
	}
	d.Attempts, d.Status, d.LastError, d.UpdatedAt, d.NextAttemptAt = 99, StatusDead, "boom", now.Add(time.Minute), time.Time{}
	mustOK(t, s.UpdateDelivery(ctx, d))
	list, err := s.ListDeliveries(ctx, "s", 10)
	if err != nil || len(list) != 1 || list[0].Attempts != 2 || list[0].Status != StatusDead || list[0].LastError != "boom" || !list[0].NextAttemptAt.IsZero() {
		t.Fatalf("update roundtrip: %+v, %v", list, err)
	}
}

func TestManager_DrivenBySQLStore_EndToEnd(t *testing.T) {
	_, store := openSQLStore(t)
	var calls atomic.Int32
	srv := okServer(t, &calls)
	mgr := startFastManager(t, store, Options{MaxAttempts: 3, Backoff: []time.Duration{0}})
	ctx := context.Background()
	_, err := mgr.Subscribe(ctx, Subscriber{URL: srv.URL, Secret: "x"})
	mustOK(t, err)
	_, err = mgr.Publish(ctx, "orders.created", []byte(`{"id":1}`))
	mustOK(t, err)
	waitFor(t, func() bool { return calls.Load() > 0 }, 5*time.Second, "SQL-backed manager never delivered")
}

func TestSQLStore_UnsafeTableRejected(t *testing.T) {
	db, _ := openSQLStore(t)
	if _, err := NewSQLStore(db, WithSQLSubscribersTable("bad name")); err == nil {
		t.Fatal("unsafe subscribers table accepted")
	}
	if _, err := NewSQLStore(db, WithSQLDeliveriesTable("bad name")); err == nil {
		t.Fatal("unsafe deliveries table accepted")
	}
}

func TestSQLStoreCorruptColumnsAreErrors(t *testing.T) {
	db, s := openSQLStore(t)
	ctx := context.Background()
	sub := Subscriber{ID: "sub-1", URL: "https://example.com/hook", Secret: "topsecret", Events: []string{"*"}, Active: true}
	mustOK(t, s.AddSubscriber(ctx, sub))
	for _, col := range []string{"auth", "events"} {
		_, err := db.Exec(`UPDATE webhook_subscribers SET `+col+` = ?`, "not json")
		mustOK(t, err)
		if _, err := s.GetSubscriber(ctx, "sub-1"); err == nil {
			t.Errorf("corrupt %s column read back as subscriber", col)
		}
		mustOK(t, s.AddSubscriber(ctx, sub))
	}
}

func TestSQLStoreConstructsOnPostgres(t *testing.T) {
	db := pgtest.DB(t)
	codec, err := NewAESGCMSecretCodec(make([]byte, 32))
	mustOK(t, err)
	store, err := NewSQLStore(db, WithSQLSecretCodec(codec))
	mustOK(t, err)
	ctx, now := context.Background(), time.Now().UTC()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "s1", URL: "https://example.com/hook", Secret: "shh", Events: []string{"a"}, Active: true, Created: now}))
	mustOK(t, store.AddDelivery(ctx, Delivery{ID: "d1", SubscriberID: "s1", Event: "a", Payload: []byte(`{"k":"v"}`), Status: "pending", CreatedAt: now, UpdatedAt: now}))
	if got, err := store.ListDeliveries(ctx, "s1", 10); err != nil || len(got) != 1 || string(got[0].Payload) != `{"k":"v"}` {
		t.Fatalf("payload did not round-trip: %+v, %v", got, err)
	}
}

func TestSQLInboundStoreConstructsOnPostgres(t *testing.T) {
	store, err := NewSQLInboundStore(pgtest.DB(t))
	mustOK(t, err)
	ctx, now := context.Background(), time.Now().UTC()
	mustOK(t, store.AddEnvelope(ctx, InboundEnvelope{ID: "e1", Source: "stripe", DedupeKey: "evt_1", Payload: []byte(`{"id":"evt_1"}`), Status: "pending", ReceivedAt: now, UpdatedAt: now}))
	if got, err := store.GetEnvelope(ctx, "e1"); err != nil || got == nil || string(got.Payload) != `{"id":"evt_1"}` {
		t.Fatalf("payload did not round-trip: %+v, %v", got, err)
	}
}

func checkDueDeliveryOrder(t *testing.T, store Store) {
	t.Helper()
	ctx, now := context.Background(), utcBase
	for _, d := range []Delivery{
		{ID: "a-due", NextAttemptAt: now.Add(-time.Second)},
		{ID: "z-due", NextAttemptAt: now.Add(-time.Minute)},
		{ID: "z-unset"},
		{ID: "a-unset"},
		{ID: "now", NextAttemptAt: now},
		{ID: "future", NextAttemptAt: now.Add(time.Hour)},
	} {
		d.SubscriberID, d.Event, d.Payload, d.Status, d.CreatedAt, d.UpdatedAt = "s", "event", []byte("{}"), StatusPending, now, now
		mustOK(t, store.AddDelivery(ctx, d))
	}
	want := []string{"a-unset", "z-unset", "z-due", "a-due"}
	if due, err := store.DueDeliveries(ctx, now, len(want)); err != nil || !slices.Equal(deliveryIDs(due), want) {
		t.Errorf("due = %v, %v; want %v", deliveryIDs(due), err, want)
	}
	claimed, err := store.(LeasedStore).ClaimDueDeliveries(ctx, now, len(want), time.Minute)
	if err != nil || !slices.Equal(deliveryIDs(claimed), want) {
		t.Errorf("claimed = %v, %v; want %v", deliveryIDs(claimed), err, want)
	}
	for _, d := range claimed {
		if d.Attempts != 1 || !d.NextAttemptAt.Equal(now.Add(time.Minute)) {
			t.Errorf("claimed row lost attempt/lease: %+v", d)
		}
	}
	if due, err := store.DueDeliveries(ctx, now, 0); err != nil || !slices.Equal(deliveryIDs(due), []string{"now"}) {
		t.Errorf("due after claim = %v, %v; want [now]", deliveryIDs(due), err)
	}
}

func TestDueDeliveryOrderParity(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkDueDeliveryOrder(t, NewMemoryStore()) })
	forWebhookSQL(t, func(t *testing.T, db *sql.DB, store *SQLStore) {
		checkDueDeliveryOrder(t, store)
		t.Run("custom table", func(t *testing.T) {
			custom, err := NewSQLStore(db, WithSQLDeliveriesTable("due"), WithSQLAllowPlaintext())
			mustOK(t, err)
			checkDueDeliveryOrder(t, custom)
		})
	})
}

func seedLegacyWebhookTimes(t *testing.T, db *sql.DB, store *SQLStore, inbound *SQLInboundStore, cutoff time.Time) {
	t.Helper()
	ctx := context.Background()
	for _, row := range []struct {
		id, raw string
		at      time.Time
	}{
		{"old", "2026-11-19 09:00:00+00:00", cutoff.Add(-time.Hour)},
		{"recent", "2026-11-19 08:00:00-05:00", cutoff.Add(3 * time.Hour)},
	} {
		for _, status := range []DeliveryStatus{StatusSuccess, StatusDead} {
			id := row.id + "-" + string(status)
			mustOK(t, store.AddDelivery(ctx, Delivery{ID: id, SubscriberID: string(status), Event: "event", Payload: []byte("{}"), Status: status, CreatedAt: row.at, UpdatedAt: row.at}))
			_, err := db.Exec("UPDATE webhook_deliveries SET created_at=$1, updated_at=$1 WHERE id=$2", row.raw, id)
			mustOK(t, err)
		}
		env := sampleEnvelope(row.id)
		env.Status, env.ReceivedAt, env.UpdatedAt = InboundStatusProcessed, row.at, row.at
		mustOK(t, inbound.AddEnvelope(ctx, env))
		_, err := db.Exec("UPDATE webhook_inbound SET received_at=$1, updated_at=$1 WHERE id=$2", row.raw, row.id)
		mustOK(t, err)
	}
}

func checkLegacyWebhookTimes(t *testing.T, db *sql.DB, store *SQLStore) {
	t.Helper()
	ctx := context.Background()
	inbound, err := NewSQLInboundStore(db)
	mustOK(t, err)
	cutoff := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	seedLegacyWebhookTimes(t, db, store, inbound, cutoff)

	store = openPlaintext(t, db)
	inbound, err = NewSQLInboundStore(db)
	mustOK(t, err)
	if d, err := store.ListDeliveries(ctx, string(StatusSuccess), 1); err != nil || !slices.Equal(deliveryIDs(d), []string{"recent-success"}) {
		t.Errorf("delivery list = %v, %v", deliveryIDs(d), err)
	}
	if d, err := store.ListDeadDeliveries(ctx, 1); err != nil || !slices.Equal(deliveryIDs(d), []string{"recent-dead"}) {
		t.Errorf("dead list = %v, %v", deliveryIDs(d), err)
	}
	if e, err := inbound.ListEnvelopes(ctx, string(InboundStatusProcessed), 1); err != nil || len(e) != 1 || e[0].ID != "recent" {
		t.Errorf("envelope list = %+v, %v", e, err)
	}
	if n, err := store.ReapTerminalBefore(ctx, cutoff); n != 1 || err != nil {
		t.Errorf("delivery retention = %d, %v", n, err)
	}
	if d, err := store.ListDeliveries(ctx, string(StatusSuccess), 0); err != nil || !slices.Equal(deliveryIDs(d), []string{"recent-success"}) {
		t.Errorf("deliveries after retention = %v, %v", deliveryIDs(d), err)
	}
	if n, err := inbound.ReapTerminalBefore(ctx, cutoff); n != 1 || err != nil {
		t.Errorf("envelope retention = %d, %v", n, err)
	}
	if recent, err := inbound.GetEnvelope(ctx, "recent"); recent == nil || err != nil {
		t.Errorf("recent envelope = %v, %v", recent, err)
	}
}

func TestLegacyWebhookTimesParity(t *testing.T) {
	forWebhookSQL(t, checkLegacyWebhookTimes)
}

func assertDeliveryExact(t *testing.T, store *SQLStore, want Delivery) {
	t.Helper()
	rows, err := store.ListDeliveries(context.Background(), want.SubscriberID, 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read delivery = %+v, %v", rows, err)
	}
	got := rows[0]
	same := got.ID == want.ID && got.SubscriberID == want.SubscriberID && got.Event == want.Event &&
		slices.Equal(got.Payload, want.Payload) && got.Status == want.Status && got.LastError == want.LastError &&
		got.Owner == want.Owner && got.Attempts == want.Attempts && got.ResponseStatus == want.ResponseStatus &&
		got.ResponseBody == want.ResponseBody && got.CreatedAt.Equal(want.CreatedAt) &&
		got.UpdatedAt.Equal(want.UpdatedAt) && got.NextAttemptAt.Equal(want.NextAttemptAt)
	if !same {
		t.Fatalf("delivery = %+v; want %+v", got, want)
	}
}

func TestWebhookWriteParity(t *testing.T) {
	forWebhookSQL(t, func(t *testing.T, db *sql.DB, _ *SQLStore) {
		ctx := context.Background()
		store, err := NewSQLStore(db, WithSQLSubscribersTable("excluded"), WithSQLAllowPlaintext())
		mustOK(t, err)
		first := Subscriber{ID: "sub", URL: "https://example.com/old", Secret: "old", Active: true, Events: []string{"old"}, Created: utcBase}
		updated := Subscriber{ID: first.ID, URL: "https://example.com/new", Secret: "new", Events: []string{"new"},
			Auth: Auth{Kind: AuthBearer, Token: "new-token"}, Created: utcBase.Add(time.Hour)} // not-a-secret: test fixture token
		mustOK(t, store.AddSubscriber(ctx, first))
		mustOK(t, store.AddSubscriber(ctx, updated))
		got, err := store.GetSubscriber(ctx, first.ID)
		if err != nil || got == nil || got.URL != updated.URL || got.Secret != updated.Secret || got.Auth != updated.Auth || !slices.Equal(got.Events, updated.Events) || got.Active || !got.Created.Equal(first.Created) {
			t.Fatalf("upsert = %+v, %v", got, err)
		}
		d := Delivery{
			ID: "del", SubscriberID: first.ID, Event: "new", Payload: []byte("{}"), Attempts: 3, Status: StatusPending,
			LastError: "previous", Owner: "user", NextAttemptAt: utcBase, CreatedAt: utcBase.Add(-time.Minute),
			UpdatedAt: utcBase.Add(-time.Second), ResponseStatus: 503, ResponseBody: "try again",
		}
		mustOK(t, store.AddDelivery(ctx, d))
		assertDeliveryExact(t, store, d)
		d.LastError, d.ResponseStatus, d.ResponseBody, d.NextAttemptAt, d.UpdatedAt, d.unclaimedAttempt = "retry", 500, "busy", utcBase.Add(time.Minute), utcBase, true
		mustOK(t, store.UpdateDelivery(ctx, d))
		d.Attempts++
		assertDeliveryExact(t, store, d)
		d.Status, d.LastError, d.ResponseStatus, d.ResponseBody, d.NextAttemptAt, d.UpdatedAt, d.unclaimedAttempt = StatusSuccess, "", 200, "ok", time.Time{}, utcBase.Add(time.Minute), false
		mustOK(t, store.UpdateDelivery(ctx, d))
		assertDeliveryExact(t, store, d)
	})
}

func TestSQLiteClaimAcrossZones(t *testing.T) {
	_, s := openSQLStore(t)
	ctx := context.Background()
	addPendingAt(t, s, "d1", utcBase.In(zoneE))
	if got, err := s.ClaimDueDeliveries(ctx, utcBase.Add(time.Second).In(zoneW), 10, time.Minute); err != nil || len(got) != 1 {
		t.Fatalf("west worker claimed %v, %v", got, err)
	}
	if again, err := s.ClaimDueDeliveries(ctx, utcBase.Add(2*time.Second).In(zoneE), 10, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("east worker re-claimed %v, %v", again, err)
	}
	if due, err := s.DueDeliveries(ctx, utcBase.Add(2*time.Second).In(zoneE), 10); err != nil || len(due) != 0 {
		t.Fatalf("DueDeliveries inside lease = %v, %v", due, err)
	}
}

func TestSQLiteFencesHoldWithZonedClock(t *testing.T) {
	_, s := openSQLStore(t)
	ctx := context.Background()
	addPendingAt(t, s, "d1", utcBase)
	addPendingAt(t, s, "d2", utcBase)
	got, err := s.ClaimDueDeliveries(ctx, utcBase.In(zoneW), 10, time.Minute)
	if err != nil || len(got) != 2 {
		t.Fatalf("claim = %v, %v", got, err)
	}
	byID := map[string]Delivery{got[0].ID: got[0], got[1].ID: got[1]}
	d := byID["d1"]
	d.Status, d.LastError, d.NextAttemptAt, d.UpdatedAt = StatusPending, "http 500", utcBase.Add(time.Hour).In(zoneW), utcBase.In(zoneW)
	mustOK(t, s.UpdateDelivery(ctx, d))
	mustOK(t, s.releaseClaim(ctx, byID["d2"], utcBase.Add(time.Second).In(zoneE)))
	if r1 := findDelivery(t, s, "d1"); r1.LastError != "http 500" || !r1.NextAttemptAt.Equal(utcBase.Add(time.Hour)) {
		t.Errorf("d1 retry missed fence: %+v", r1)
	}
	if r2 := findDelivery(t, s, "d2"); r2.Attempts != 0 || !r2.NextAttemptAt.Equal(utcBase.Add(time.Second)) {
		t.Errorf("d2 release missed fence: %+v", r2)
	}
	if got, err = s.ClaimDueDeliveries(ctx, utcBase.Add(2*time.Second).In(zoneW), 10, 2*time.Hour); err != nil || len(got) != 1 || got[0].ID != "d2" {
		t.Fatalf("claim after release = %v, %v", got, err)
	}
	if got, err = s.ClaimDueDeliveries(ctx, utcBase.Add(30*time.Minute).In(zoneE), 10, time.Minute); err != nil || len(got) != 0 {
		t.Fatalf("claim before retry due = %v, %v", got, err)
	}
}

func TestSQLiteListOrderAcrossZones(t *testing.T) {
	_, s := openSQLStore(t)
	addPendingAt(t, s, "older", utcBase.In(zoneE))
	addPendingAt(t, s, "newer", utcBase.Add(time.Minute).In(zoneW))
	if list, err := s.ListDeliveries(context.Background(), "s", 10); err != nil || len(list) != 2 || list[0].ID != "newer" {
		t.Fatalf("newest-first list = %+v, %v", list, err)
	}
}

func TestSQLiteReapAcrossZones(t *testing.T) {
	_, s := openSQLStore(t)
	ctx := context.Background()
	mustOK(t, s.AddDelivery(ctx, Delivery{ID: "done", SubscriberID: "s", Event: "e", Payload: []byte("p"), Status: StatusSuccess, CreatedAt: utcBase.In(zoneE), UpdatedAt: utcBase.In(zoneE)}))
	addPendingAt(t, s, "settled", utcBase)
	mustOK(t, s.UpdateDelivery(ctx, Delivery{ID: "settled", Status: StatusSuccess, UpdatedAt: utcBase.In(zoneE)}))
	if n, err := s.ReapTerminalBefore(ctx, utcBase.Add(-time.Hour).In(zoneW)); err != nil || n != 0 {
		t.Fatalf("reap before = %d, %v", n, err)
	}
	if n, err := s.ReapTerminalBefore(ctx, utcBase.Add(time.Hour).In(zoneW)); err != nil || n != 2 {
		t.Fatalf("reap after = %d, %v", n, err)
	}
}

func TestSQLiteInboundAcrossZones(t *testing.T) {
	_, s := openInboundSQLStore(t)
	ctx := context.Background()
	older, newer := sampleEnvelope("older"), sampleEnvelope("newer")
	older.ReceivedAt, older.UpdatedAt = utcBase.In(zoneE), utcBase.In(zoneE)
	newer.ReceivedAt, newer.UpdatedAt = utcBase.Add(time.Minute).In(zoneW), utcBase.Add(time.Minute).In(zoneW)
	mustOK(t, s.AddEnvelope(ctx, older))
	mustOK(t, s.AddEnvelope(ctx, newer))
	if list, err := s.ListEnvelopes(ctx, "", 0); err != nil || len(list) != 2 || list[0].ID != "newer" {
		t.Fatalf("newest-first envelopes = %+v, %v", list, err)
	}
	for _, e := range []InboundEnvelope{older, newer} {
		e.Status, e.UpdatedAt = InboundStatusProcessed, utcBase.Add(time.Minute).In(zoneE)
		mustOK(t, s.UpdateEnvelope(ctx, e))
	}
	direct := sampleEnvelope("direct")
	direct.Status, direct.ReceivedAt, direct.UpdatedAt = InboundStatusProcessed, utcBase.In(zoneE), utcBase.In(zoneE)
	mustOK(t, s.AddEnvelope(ctx, direct))
	if n, err := s.ReapTerminalBefore(ctx, utcBase.Add(-time.Hour).In(zoneW)); err != nil || n != 0 {
		t.Fatalf("reap before = %d, %v", n, err)
	}
	if n, err := s.ReapTerminalBefore(ctx, utcBase.Add(time.Hour).In(zoneW)); err != nil || n != 3 {
		t.Fatalf("reap after = %d, %v", n, err)
	}
}

func TestSQLiteStoreRewritesZonedDueTimes(t *testing.T) {
	db, s := openSQLStore(t)
	ctx := context.Background()
	_, err := db.ExecContext(ctx, s.deliveryInsert(), "old", "s", "e", []byte("p"), 0,
		string(StatusPending), "", utcBase.In(zoneE), utcBase.In(zoneE), utcBase.In(zoneE), "", 0, "")
	mustOK(t, err)
	s2 := openPlaintext(t, db)
	if got, err := s2.ClaimDueDeliveries(ctx, utcBase.Add(time.Second), 10, time.Minute); err != nil || len(got) != 1 {
		t.Fatalf("claim after reopen = %v, %v", got, err)
	}
	mustOK(t, rewriteSQLiteTime(db, s2.delTable, "old", query.TimeFix{Col: "next_attempt_at", Read: "2026-10-30 22:00:00+10:00", At: utcBase}))
	if again, err := s2.ClaimDueDeliveries(ctx, utcBase.Add(2*time.Second), 10, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("claim inside lease = %v, %v", again, err)
	}
}

func TestTerminalRowsReapedAfterWindow(t *testing.T) {
	ctx, old := context.Background(), time.Now().UTC().Add(-45*24*time.Hour).Truncate(time.Second)
	db, store := openSQLStore(t)
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "sub-old", URL: "https://example.com/hook", Secret: "s", Events: []string{"*"}, Active: true, Created: old}))
	mustOK(t, store.AddDelivery(ctx, Delivery{ID: "d-old", SubscriberID: "sub-old", Event: "evt.old", Payload: []byte(`{}`), Status: StatusSuccess, CreatedAt: old, UpdatedAt: old}))
	_, err := db.Exec(`UPDATE webhook_deliveries SET created_at = ?, updated_at = ?, next_attempt_at = NULL WHERE id = ?`, old, old, "d-old")
	mustOK(t, err)
	idb, inbound := openInboundSQLStore(t)
	mustOK(t, inbound.AddEnvelope(ctx, InboundEnvelope{ID: "env-old", Source: "github", Payload: []byte(`{}`), Status: InboundStatusProcessed, ReceivedAt: old, UpdatedAt: old}))
	_, err = idb.Exec(`UPDATE webhook_inbound SET received_at = ?, updated_at = ? WHERE id = ?`, old, old, "env-old")
	mustOK(t, err)
	mgr := New(store, Options{AllowPrivateNetworks: true, Retention: 30 * 24 * time.Hour, InboundStore: inbound})
	for range 3 {
		mgr.tick(ctx)
	}
	if rows, err := store.ListDeliveries(ctx, "sub-old", 100); err != nil || len(rows) != 0 {
		t.Errorf("old delivery survived retention: %+v, %v", rows, err)
	}
	if envs, err := inbound.ListEnvelopes(ctx, "", 0); err != nil || len(envs) != 0 {
		t.Errorf("old envelope survived retention: %+v, %v", envs, err)
	}
}

func TestNegativeRetentionIsOff(t *testing.T) {
	if got := New(NewMemoryStore(), Options{Retention: -time.Hour}).opts.Retention; got != 0 {
		t.Errorf("negative Retention = %s, want 0", got)
	}
}

func TestRetentionStartsWhenDeliveryCompletes(t *testing.T) {
	eachLeasedStore(t, func(t *testing.T, store LeasedStore) {
		clock := time.Now().UTC().Truncate(time.Second)
		rt := &slowReceiverRT{clock: &clock, step: 8 * time.Second, byID: map[string]int{}}
		m := New(store, Options{Retention: 5 * time.Second, AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 10 * time.Second, Transport: rt}})
		m.nowFn = rt.now
		ctx := t.Context()
		sub, err := m.Subscribe(ctx, Subscriber{URL: "https://receiver.example/hook", Secret: "s"})
		mustOK(t, err)
		_, err = m.Publish(ctx, "evt", []byte(`{}`))
		mustOK(t, err)
		m.tick(ctx)
		if rows, err := store.ListDeliveries(ctx, sub.ID, 1); err != nil || len(rows) != 1 || rows[0].Status != StatusSuccess || !rows[0].UpdatedAt.Equal(clock) {
			t.Fatalf("deliveries = %+v, %v", rows, err)
		}
		clock = clock.Add(6 * time.Second)
		m.tick(ctx)
		if rows, err := store.ListDeliveries(ctx, sub.ID, 1); err != nil || len(rows) != 0 {
			t.Fatalf("deliveries after retention = %+v, %v", rows, err)
		}
	})
}

func TestEraseRemovesOwnedDeliveries(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLStore(db, WithSQLAllowPlaintext(), WithSQLDeliveriesTable("outgoing"), WithSQLSubscribersTable("outgoing_subs"))
	mustOK(t, err)
	ctx := context.Background()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "s1", URL: "https://example.com/hook", Secret: "x", Events: []string{"order.*"}, Active: true}))
	m := New(store, Options{})
	for _, owner := range []string{"victim", "bystander", ""} {
		if n, err := m.PublishFor(ctx, owner, "order.created", []byte(`{"for":"`+owner+`"}`)); err != nil || n != 1 {
			t.Fatalf("PublishFor %q = %d, %v", owner, n, err)
		}
	}
	app := framework.NewApp(framework.WithDB(db))
	if n := exportLines(t, app, "webhook_deliveries-outgoing"); n != 3 {
		t.Errorf("export holds %d deliveries, want 3", n)
	}
	_, err = app.EraseUserData(ctx, "victim")
	mustOK(t, err)
	ds, err := store.ListDeliveries(ctx, "s1", 10)
	mustOK(t, err)
	owners := make([]string, 0, len(ds))
	for _, d := range ds {
		owners = append(owners, d.Owner+"="+string(d.Payload))
	}
	slices.Sort(owners)
	if want := []string{`={"for":""}`, `bystander={"for":"bystander"}`}; !slices.Equal(owners, want) {
		t.Errorf("deliveries after erase %v, want %v", owners, want)
	}
}

func TestEraseRemovesOwnedEnvelopes(t *testing.T) {
	db := sqltest.OpenMemory(t)
	store, err := NewSQLInboundStore(db, WithInboundTable("incoming"))
	mustOK(t, err)
	h, err := IngestHandler(IngestConfig{
		Source:   "billing",
		Verifier: func(*http.Request, []byte) error { return nil },
		Store:    store,
		Owner:    func(r *http.Request, _ []byte) string { return r.Header.Get("X-Account") },
	})
	mustOK(t, err)
	for _, acct := range []string{"victim", "bystander", ""} {
		req := httptest.NewRequest(http.MethodPost, "/hooks/billing", strings.NewReader(`{"acct":"`+acct+`"}`))
		req.Header.Set("X-Account", acct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("ingest %q: status %d", acct, rec.Code)
		}
	}
	ctx, app := context.Background(), framework.NewApp(framework.WithDB(db))
	if n := exportLines(t, app, "webhook_inbound-incoming"); n != 3 {
		t.Errorf("export holds %d envelopes, want 3", n)
	}
	_, err = app.EraseUserData(ctx, "victim")
	mustOK(t, err)
	es, err := store.ListEnvelopes(ctx, "", 10)
	mustOK(t, err)
	owners := make([]string, 0, len(es))
	for _, e := range es {
		owners = append(owners, e.Owner+"="+string(e.Payload))
	}
	slices.Sort(owners)
	if want := []string{`={"acct":""}`, `bystander={"acct":"bystander"}`}; !slices.Equal(owners, want) {
		t.Errorf("envelopes after erase %v, want %v", owners, want)
	}
}

func TestWebhookStoresAddOwnerColumn(t *testing.T) {
	db := sqltest.OpenMemory(t)
	execAll(t, db, []string{
		`CREATE TABLE webhook_deliveries (id TEXT PRIMARY KEY, subscriber_id TEXT NOT NULL, event TEXT NOT NULL,
			payload BLOB NOT NULL, attempts INTEGER NOT NULL, status TEXT NOT NULL, last_error TEXT NOT NULL,
			next_attempt_at DATETIME, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`,
		`CREATE TABLE webhook_inbound (id TEXT PRIMARY KEY, source TEXT NOT NULL, dedupe_key TEXT NOT NULL DEFAULT '',
			headers TEXT NOT NULL DEFAULT '{}', payload BLOB NOT NULL, status TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
			received_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`,
	})
	for range 2 {
		_ = openPlaintext(t, db)
		_, err := NewSQLInboundStore(db)
		mustOK(t, err)
	}
	for _, table := range []string{"webhook_deliveries", "webhook_inbound"} {
		_, err := db.Exec(`SELECT owner FROM ` + table)
		mustOK(t, err)
	}
}

func TestSubscribersTableNamedExcluded(t *testing.T) {
	forWebhookSQL(t, func(t *testing.T, db *sql.DB, _ *SQLStore) {
		s, err := NewSQLStore(db, WithSQLAllowPlaintext(), WithSQLSubscribersTable("excluded"))
		mustOK(t, err)
		ctx := context.Background()
		sub := Subscriber{ID: "s1", URL: "https://a.example/hook", Secret: "k", Events: []string{"e"}, Active: true, Created: time.Now()}
		mustOK(t, s.AddSubscriber(ctx, sub))
		sub.URL = "https://b.example/hook"
		mustOK(t, s.AddSubscriber(ctx, sub))
		if got, err := s.GetSubscriber(ctx, "s1"); err != nil || got == nil || got.URL != sub.URL {
			t.Fatalf("after upsert = %+v, %v", got, err)
		}
	})
}

func checkRevisionGuardsOnStore(t *testing.T, s Store, scope Scope) {
	t.Helper()
	ctx := context.Background()
	base := Subscriber{ID: "r1", URL: "https://example.com/h", Secret: "x", Events: []string{"*"}, Active: true, Owner: scope.Owner, Tenant: scope.Tenant, Created: time.Now()}
	mustOK(t, s.AddSubscriber(ctx, base))
	a, _ := s.GetSubscriber(ctx, "r1")
	b, _ := s.GetSubscriber(ctx, "r1")
	if a == nil || a.Revision != 1 {
		t.Fatalf("revision after first write = %+v", a)
	}
	a.URL = "https://example.com/a"
	mustOK(t, s.AddSubscriber(ctx, *a))
	b.URL = "https://example.com/stale"
	if err := s.AddSubscriber(ctx, *b); !errors.Is(err, ErrConflict) {
		t.Errorf("stale revision write = %v, want ErrConflict", err)
	}
	if got, _ := s.GetSubscriber(ctx, "r1"); got.URL != "https://example.com/a" || got.Revision != 2 {
		t.Errorf("after stale write = %s rev %d", got.URL, got.Revision)
	}
	blind := base
	blind.URL = "https://example.com/blind"
	mustOK(t, s.AddSubscriber(ctx, blind))
	if got, _ := s.GetSubscriber(ctx, "r1"); got.URL != "https://example.com/blind" || got.Revision != 3 {
		t.Errorf("after blind write = %s rev %d", got.URL, got.Revision)
	}
	ghost := base
	ghost.ID, ghost.Revision = "never-stored", 4
	if err := s.AddSubscriber(ctx, ghost); !errors.Is(err, ErrConflict) {
		t.Errorf("missing id write = %v, want ErrConflict", err)
	}
	if got, _ := s.GetSubscriber(ctx, "never-stored"); got != nil {
		t.Error("missing id stored")
	}
	if !scope.IsGlobal() {
		moved, _ := s.GetSubscriber(ctx, "r1")
		moved.Owner, moved.Tenant = "someone-else", ""
		if err := s.AddSubscriber(ctx, *moved); !errors.Is(err, ErrScopeChange) {
			t.Errorf("scope change = %v, want ErrScopeChange", err)
		}
	}
}

func TestSubscriberRevisionGuardsStaleWritesOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) { checkRevisionGuardsOnStore(t, s, Scope{Owner: "a", Tenant: "t1"}) })
	t.Run("sqlite-unscoped", func(t *testing.T) {
		_, s := openSQLStore(t)
		checkRevisionGuardsOnStore(t, s, Scope{})
	})
}

func TestStaleSubscribeCannotRevertARotation(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx := context.Background()
		m := New(s, Options{Scoped: true})
		sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "old"})
		mustOK(t, err)
		stale, err := m.SubscriberIn(ctx, Scope{Owner: "a"}, sub.ID)
		mustOK(t, err)
		_, err = m.RotateSecret(ctx, sub.ID, "new", 0)
		mustOK(t, err)
		stale.Events = []string{"order.paid"}
		if _, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, stale); !errors.Is(err, ErrConflict) {
			t.Errorf("stale Subscribe = %v, want ErrConflict", err)
		}
		if got, _ := s.GetSubscriber(ctx, sub.ID); got.Secret != "new" {
			t.Errorf("stale write reverted rotation: %q", got.Secret)
		}
	})
}

func checkRotateRetryOnConflict(t *testing.T, store *interleavingStore, id string, rotate func() error) {
	t.Helper()
	store.write = func(other Subscriber) {
		other.Events = []string{"order.paid"}
		if err := store.MemoryStore.AddSubscriber(context.Background(), other); err != nil {
			t.Error(err)
		}
	}
	store.armed.Store(true)
	mustOK(t, rotate())
	got, _ := store.MemoryStore.GetSubscriber(context.Background(), id)
	if got.Secret != "new" || !slices.Equal(got.Events, []string{"order.paid"}) {
		t.Errorf("after retry = secret %q events %v", got.Secret, got.Events)
	}
}

func TestRotateSecretRetriesOnConflict(t *testing.T) {
	ctx, store := context.Background(), &interleavingStore{MemoryStore: NewMemoryStore()}
	m := New(store, Options{})
	sub, err := m.Subscribe(ctx, Subscriber{URL: "https://example.com/h", Secret: "old"})
	mustOK(t, err)
	checkRotateRetryOnConflict(t, store, sub.ID, func() error { _, err := m.RotateSecret(ctx, sub.ID, "new", 0); return err })
}

func TestRotateSecretInRetriesOnConflict(t *testing.T) {
	ctx, store := context.Background(), &interleavingStore{MemoryStore: NewMemoryStore()}
	m := New(store, Options{Scoped: true})
	sub, err := m.SubscribeIn(ctx, Scope{Owner: "a"}, Subscriber{URL: "https://example.com/h", Secret: "old"})
	mustOK(t, err)
	checkRotateRetryOnConflict(t, store, sub.ID, func() error { _, err := m.RotateSecretIn(ctx, Scope{Owner: "a"}, sub.ID, "new", 0); return err })
}

func TestSubscribeRefusesBadRotationState(t *testing.T) {
	m, ctx := New(NewMemoryStore(), Options{}), context.Background()
	for name, sub := range map[string]Subscriber{
		"nul previous":  {PreviousSecret: "old\x00", PreviousSecretUntil: time.Now().Add(time.Hour)},
		"far overlap":   {PreviousSecret: "old", PreviousSecretUntil: time.Now().Add(MaxRotationOverlap + time.Hour)},
		"negative rev":  {Revision: -1},
		"invalid utf-8": {PreviousSecret: "\xff", PreviousSecretUntil: time.Now().Add(time.Hour)},
	} {
		sub.URL, sub.Secret = "https://example.com/h", "x"
		if _, err := m.Subscribe(ctx, sub); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: Subscribe = %v, want ErrRefused", name, err)
		}
	}
	if subs, _ := m.Subscribers(ctx); len(subs) != 0 {
		t.Errorf("refused subscribers stored: %d", len(subs))
	}
}

func TestExpiredPreviousSecretIsNotDecoded(t *testing.T) {
	ctx, db := context.Background(), sqltest.OpenMemory(t)
	oldKey := testCodec(t)
	newKey, err := NewAESGCMSecretCodec([]byte("fedcba9876543210fedcba9876543210"))
	mustOK(t, err)
	old, err := NewSQLStore(db, WithSQLSecretCodec(oldKey))
	mustOK(t, err)
	for id, until := range map[string]time.Time{"expired": time.Now().Add(-time.Minute), "live": time.Now().Add(time.Hour)} {
		mustOK(t, old.AddSubscriber(ctx, Subscriber{ID: id, URL: "https://example.com/h", Secret: "s", Events: []string{"*"}, Active: true, PreviousSecret: "p", PreviousSecretUntil: until, Created: time.Now()}))
		resealed, _ := newKey.Encode("s")
		_, err = db.Exec("UPDATE webhook_subscribers SET secret = ? WHERE id = ?", resealed, id)
		mustOK(t, err)
	}
	current, err := NewSQLStore(db, WithSQLSecretCodec(newKey))
	mustOK(t, err)
	if got, err := current.GetSubscriber(ctx, "expired"); err != nil || got == nil || got.Secret != "s" || got.PreviousSecret != "" || !got.PreviousSecretUntil.IsZero() {
		t.Errorf("expired previous under new key = %+v, %v", got, err)
	}
	if _, err := current.GetSubscriber(ctx, "live"); err == nil {
		t.Error("live previous sealed with retired key decoded")
	}
}

func TestAuthOnNextHeaderIsRefused(t *testing.T) {
	f := SignatureFormat{Header: "X-Acme-Sig", TimestampHeader: "X-Acme-Ts", Signed: "{timestamp}.{body}", NextHeader: "X-Acme-Sig-Next"}
	var c capture
	srv := c.server(t)
	m := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, AllowPlaintextAuth: true, Signature: &f})
	ctx := context.Background()
	bad := Subscriber{URL: srv.URL, Secret: "x", Auth: Auth{Kind: AuthAPIKey, Token: "k", Header: "x-acme-sig-next"}}
	if _, err := m.Subscribe(ctx, bad); !errors.Is(err, errAuthOnSignatureHeader) {
		t.Errorf("Subscribe on NextHeader = %v", err)
	}
	bad.ID, bad.Active, bad.Events = "stored", true, []string{"*"}
	mustOK(t, m.store.AddSubscriber(ctx, bad))
	_, err := m.Publish(ctx, "order.paid", []byte(`{}`))
	mustOK(t, err)
	ds, _ := m.store.ListDeliveries(ctx, "stored", 0)
	m.attempt(ctx, ds[0])
	ds, _ = m.store.ListDeliveries(ctx, "stored", 0)
	if len(c.reqs) != 0 || ds[0].LastError != errAuthOnSignatureHeader.Error() {
		t.Errorf("reqs=%d err=%q", len(c.reqs), ds[0].LastError)
	}
}

func TestVerifyRequestLeavesHeadersUnchanged(t *testing.T) {
	h := http.Header{SignatureHeader: []string{"t=1,v1=00"}}
	VerifyRequest("secret", h, "order.paid", "d1", []byte(`{}`), time.Minute)
	if len(h) != 1 || h.Get(EventHeader) != "" || h.Get(DeliveryIDHeader) != "" {
		t.Errorf("VerifyRequest mutated headers: %v", h)
	}
}

func TestSubscribeReturnsTheStoredRevision(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx, in := context.Background(), Scope{Owner: "a"}
		m := New(s, Options{Scoped: true})
		check := func(got Subscriber, err error) Subscriber {
			t.Helper()
			mustOK(t, err)
			if stored, _ := s.GetSubscriber(ctx, got.ID); stored == nil || got.Revision != stored.Revision {
				t.Fatalf("rev=%d stored=%+v", got.Revision, stored)
			}
			return got
		}
		sub := check(m.SubscribeIn(ctx, in, Subscriber{URL: "https://example.com/h", Secret: "x"}))
		sub = check(m.SubscribeIn(ctx, in, Subscriber{ID: sub.ID, URL: "https://example.com/h2", Secret: "x"}))
		for i := range 2 {
			sub.Events = []string{fmt.Sprintf("order.e%d", i)}
			sub = check(m.SubscribeIn(ctx, in, sub))
		}
	})
}

func TestFirstCreatedIsKeptAndAnsweredOnEveryStore(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx, in := context.Background(), Scope{Tenant: "t1"}
		m := New(s, Options{Scoped: true})
		first := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		now := first
		m.nowFn = func() time.Time { return now }
		check := func(got Subscriber, err error) {
			t.Helper()
			mustOK(t, err)
			if !got.Created.Equal(first) || got.CreatedBy != "ana" {
				t.Errorf("answered created %s by %q", got.Created, got.CreatedBy)
			}
			if stored, err := s.GetSubscriber(ctx, "crm"); err != nil || stored == nil || !stored.Created.Equal(first) || stored.CreatedBy != "ana" {
				t.Errorf("stored = %+v, %v", stored, err)
			}
		}
		check(m.SubscribeIn(ctx, in, Subscriber{ID: "crm", URL: "https://example.com/h", Secret: "x", CreatedBy: "ana"}))
		now = first.Add(48 * time.Hour)
		check(m.SubscribeIn(ctx, in, Subscriber{ID: "crm", URL: "https://example.com/h2", Secret: "x", CreatedBy: "bo"}))
		read, err := m.SubscriberIn(ctx, in, "crm")
		mustOK(t, err)
		read.Created, read.CreatedBy = now, "bo"
		check(m.SubscribeIn(ctx, in, read))
	})
}

func checkListedPreviousSecret(t *testing.T, m *Manager, in Scope, id, want string) {
	t.Helper()
	ctx := context.Background()
	if got, err := m.SubscriberIn(ctx, in, id); err != nil || got.PreviousSecret != want {
		t.Errorf("SubscriberIn(%s) previous=%q err=%v, want %q", id, got.PreviousSecret, err, want)
	}
	list, err := m.SubscribersIn(ctx, in)
	mustOK(t, err)
	for _, sub := range list {
		if sub.ID == id {
			if sub.PreviousSecret != want {
				t.Errorf("listed(%s) previous=%q, want %q", id, sub.PreviousSecret, want)
			}
			return
		}
	}
	t.Errorf("SubscribersIn did not list %s", id)
}

func TestPreviousSecretExpiresByTheManagerClock(t *testing.T) {
	eachScopedStore(t, func(t *testing.T, s ScopedStore) {
		ctx, in, wall := context.Background(), Scope{Owner: "a"}, time.Now()
		m := New(s, Options{Scoped: true})
		var now atomic.Int64
		m.nowFn = func() time.Time { return time.Unix(0, now.Load()) }
		for id, until := range map[string]time.Time{"ends-in-an-hour": wall.Add(time.Hour), "ended-an-hour-ago": wall.Add(-time.Hour)} {
			mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: id, URL: "https://example.com/h", Secret: "s", Events: []string{"*"}, Active: true, Owner: in.Owner, PreviousSecret: "p", PreviousSecretUntil: until, Created: wall}))
		}
		now.Store(wall.Add(2 * time.Hour).UnixNano())
		checkListedPreviousSecret(t, m, in, "ends-in-an-hour", "")
		now.Store(wall.Add(-2 * time.Hour).UnixNano())
		checkListedPreviousSecret(t, m, in, "ended-an-hour-ago", "p")
	})
}

func checkStaleWriteKeepsRotation(t *testing.T, s Store, id string) {
	t.Helper()
	ctx, m := context.Background(), New(s, Options{})
	stale, err := s.GetSubscriber(ctx, id)
	if err != nil || stale == nil {
		t.Fatalf("read = %+v, %v", stale, err)
	}
	_, err = m.RotateSecret(ctx, id, "rotated", 0)
	mustOK(t, err)
	stale.Events = []string{"order.paid"}
	if _, err := m.Subscribe(ctx, *stale); !errors.Is(err, ErrConflict) {
		t.Errorf("stale Subscribe = %v, want ErrConflict", err)
	}
	if got, err := s.GetSubscriber(ctx, id); err != nil || got.Secret != "rotated" {
		t.Errorf("after stale write secret = %q, %v", got.Secret, err)
	}
}

func TestUpgradedSubscriberRefusesStaleWrite(t *testing.T) {
	const row = `INSERT INTO webhook_subscribers (id, url, secret, events, active, created) VALUES ('old', 'https://example.com/h', 'old', '["*"]', 1, '2026-01-01 00:00:00')`
	const zeroDefault = `ALTER TABLE webhook_subscribers ADD COLUMN revision INTEGER NOT NULL DEFAULT 0`
	for _, st := range []struct {
		name, ts string
		db       func(*testing.T) *sql.DB
	}{
		{"sqlite", "DATETIME", func(t *testing.T) *sql.DB { return sqltest.OpenMemory(t) }},
		{"postgres", "TIMESTAMPTZ", pgtest.DB},
	} {
		tbl := `CREATE TABLE webhook_subscribers (id TEXT PRIMARY KEY, url TEXT NOT NULL, secret TEXT NOT NULL, events TEXT NOT NULL, active INTEGER NOT NULL, created ` + st.ts + ` NOT NULL)`
		for _, tc := range []struct {
			name          string
			before, after []string
			reopenSQLite  bool
		}{
			{"never upgraded", []string{tbl, row}, nil, false},
			{"column added at zero", []string{tbl, row, zeroDefault}, nil, false},
			{"written by an old replica", []string{tbl}, []string{row}, false},
			{"written by an old replica to a zero default", []string{tbl, zeroDefault}, []string{row}, true},
		} {
			t.Run(st.name+"/"+tc.name, func(t *testing.T) {
				db := st.db(t)
				execAll(t, db, tc.before)
				s := openPlaintext(t, db)
				execAll(t, db, tc.after)
				if st.name == "sqlite" && tc.reopenSQLite {
					s = openPlaintext(t, db)
				}
				checkStaleWriteKeepsRotation(t, s, "old")
			})
		}
	}
}

var (
	utcBase      = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	zoneW        = time.FixedZone("W", -10*3600)
	zoneE        = time.FixedZone("E", 10*3600)
	blankSecrets = []string{"", " ", "\t", " \n "}
	scopeMatrix  = []Scope{
		{}, {Owner: "a"}, {Owner: "b"}, {Tenant: "t1"}, {Tenant: "t2"},
		{Owner: "a", Tenant: "t1"}, {Owner: "a", Tenant: "t2"}, {Owner: "b", Tenant: "t1"},
	}
	_ LeasedStore     = (*SQLStore)(nil)
	_ LeasedStore     = (*MemoryStore)(nil)
	_ ReplayableStore = (*MemoryStore)(nil)
	_ ReplayableStore = (*SQLStore)(nil)
)

const formatSecret = "whsec-test-0123456789" // not-a-secret: test fixture

var acmeFormat = SignatureFormat{
	Header: "X-Acme-Signature", TimestampHeader: "X-Acme-Timestamp", Prefix: "sha256=", Signed: "{timestamp}.{body}",
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openSQLStore(t *testing.T) (*sql.DB, *SQLStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLStore(db, WithSQLAllowPlaintext())
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

func openPlaintext(t *testing.T, db *sql.DB) *SQLStore {
	t.Helper()
	s, err := NewSQLStore(db, WithSQLAllowPlaintext())
	mustOK(t, err)
	return s
}

func openScopedSQLite(t *testing.T) *SQLStore {
	t.Helper()
	s, err := NewSQLStore(sqltest.OpenMemory(t), WithSQLAllowPlaintext(), WithSQLScoping())
	mustOK(t, err)
	return s
}

func openInboundSQLStore(t *testing.T) (*sql.DB, *SQLInboundStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLInboundStore(db)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

func openBusySQLite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "busy.db"))+"?_busy_timeout=1&_journal_mode=WAL")
	mustOK(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(3)
	return db
}

func holdBusyLock(t *testing.T, ctx context.Context, db *sql.DB) <-chan error {
	t.Helper()
	blocker, err := db.Conn(ctx)
	mustOK(t, err)
	t.Cleanup(func() { _ = blocker.Close() })
	_, err = blocker.ExecContext(ctx, "BEGIN IMMEDIATE")
	mustOK(t, err)
	unlocked := make(chan error, 1)
	time.AfterFunc(75*time.Millisecond, func() {
		_, err := blocker.ExecContext(ctx, "ROLLBACK")
		unlocked <- err
	})
	return unlocked
}

func testCodec(t *testing.T) SecretCodec {
	t.Helper()
	c, err := NewAESGCMSecretCodec([]byte("0123456789abcdef0123456789abcdef"))
	mustOK(t, err)
	return c
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	mgr := New(NewMemoryStore(), Options{
		MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond, AllowPrivateNetworks: true,
	})
	mgr.Start()
	return mgr
}

func waitFor(t *testing.T, fn func() bool, max time.Duration, msg string) {
	t.Helper()
	for deadline := time.Now().Add(max); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if fn() {
			return
		}
	}
	t.Fatalf("timed out: %s", msg)
}

func okServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func statusServer(t *testing.T, code int, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func loopbackScoped(m *Manager) {
	m.scopedClient, m.scopedCredClient = m.opts.HTTPClient, m.credClient
}

func storeScoped(t *testing.T, m *Manager, s Scope, sub Subscriber) Subscriber {
	t.Helper()
	if sub.ID == "" {
		sub.ID = newID()
	}
	if len(sub.Events) == 0 {
		sub.Events = []string{"*"}
	}
	sub.Owner, sub.Tenant, sub.Active, sub.Created = s.Owner, s.Tenant, !sub.Paused, m.nowFn()
	mustOK(t, m.store.AddSubscriber(context.Background(), sub))
	return sub
}

func eachLeasedStore(t *testing.T, body func(t *testing.T, s LeasedStore)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		open func(t *testing.T) LeasedStore
	}{
		{"memory", func(*testing.T) LeasedStore { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) LeasedStore { _, s := openSQLStore(t); return s }},
		{"postgres", func(t *testing.T) LeasedStore { return openPlaintext(t, pgtest.DB(t)) }},
	} {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func eachScopedStore(t *testing.T, body func(t *testing.T, s ScopedStore)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		open func(t *testing.T) ScopedStore
	}{
		{"memory", func(*testing.T) ScopedStore { return NewMemoryStore() }},
		{"sqlite", func(t *testing.T) ScopedStore { return openScopedSQLite(t) }},
		{"postgres", func(t *testing.T) ScopedStore {
			s, err := NewSQLStore(pgtest.DB(t), WithSQLAllowPlaintext(), WithSQLScoping())
			mustOK(t, err)
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func eachInboundStore(t *testing.T, body func(t *testing.T, s InboundStore)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		open func(t *testing.T) InboundStore
	}{
		{"memory", func(*testing.T) InboundStore { return NewMemoryInboundStore() }},
		{"sqlite", func(t *testing.T) InboundStore { _, s := openInboundSQLStore(t); return s }},
		{"postgres", func(t *testing.T) InboundStore {
			s, err := NewSQLInboundStore(pgtest.DB(t))
			mustOK(t, err)
			return s
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { body(t, tc.open(t)) })
	}
}

func forWebhookSQL(t *testing.T, check func(*testing.T, *sql.DB, *SQLStore)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		db, store := openSQLStore(t)
		check(t, db, store)
	})
	t.Run("postgres", func(t *testing.T) {
		db := pgtest.DB(t)
		check(t, db, openPlaintext(t, db))
	})
}

func deliveryTransport(mgr *Manager) (*http.Transport, bool) {
	rt := mgr.opts.HTTPClient.Transport
	if u, ok := rt.(interface{ Unwrap() http.RoundTripper }); ok {
		rt = u.Unwrap()
	}
	tr, ok := rt.(*http.Transport)
	return tr, ok
}

func claimOne(t *testing.T, s LeasedStore, now time.Time) Delivery {
	t.Helper()
	got, err := s.ClaimDueDeliveries(context.Background(), now, 10, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("claim at %v = %v, %v; want one delivery", now, got, err)
	}
	return got[0]
}

func pendingDelivery(id string, at time.Time) Delivery {
	return Delivery{ID: id, SubscriberID: "s", Event: "e", Payload: []byte("p"),
		Status: StatusPending, NextAttemptAt: at, CreatedAt: at, UpdatedAt: at}
}

func addPendingAt(t *testing.T, s Store, id string, at time.Time) {
	t.Helper()
	mustOK(t, s.AddDelivery(context.Background(), pendingDelivery(id, at)))
}

func listDelivery(s Store, id string) (Delivery, error) {
	all, err := s.ListDeliveries(context.Background(), "", 100)
	if err != nil {
		return Delivery{}, err
	}
	for _, d := range all {
		if d.ID == id {
			return d, nil
		}
	}
	return Delivery{}, nil
}

func findDelivery(t *testing.T, s Store, id string) Delivery {
	t.Helper()
	all, err := s.ListDeliveries(context.Background(), "", 100)
	mustOK(t, err)
	for _, d := range all {
		if d.ID == id {
			return d
		}
	}
	t.Fatalf("delivery %q not found", id)
	return Delivery{}
}

func deliveryIDs(rows []Delivery) []string {
	ids := make([]string, 0, len(rows))
	for _, d := range rows {
		ids = append(ids, d.ID)
	}
	return ids
}

func subscriberIDs(subs []Subscriber) []string {
	out := make([]string, 0, len(subs))
	for _, s := range subs {
		out = append(out, s.ID)
	}
	return out
}

func hexMAC(secret, material string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(material))
	return hex.EncodeToString(m.Sum(nil))
}

func ghSignature(body []byte, secret string) string { return "sha256=" + hexMAC(secret, string(body)) }

func newIngestRequest(method, body string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(method, "/hook", strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func signedHeaders(body []byte, secret string) map[string]string {
	return map[string]string{SignatureHeader: SignWithTimestamp(secret, time.Now().Unix(), "", "", body)}
}

func sampleEnvelope(id string) InboundEnvelope {
	now := time.Now().UTC().Truncate(time.Second)
	return InboundEnvelope{
		ID: id, Source: "github", DedupeKey: "del-" + id,
		Headers: map[string]string{"X-Github-Event": "push"}, Payload: []byte(`{"event":"push"}`),
		Status: InboundStatusReceived, ReceivedAt: now, UpdatedAt: now,
	}
}

func respID(t *testing.T, body []byte) string {
	t.Helper()
	var m struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &m); err != nil || m.ID == "" {
		t.Fatalf("decode id from %q: %v", body, err)
	}
	return m.ID
}

func jobEnvelopeID(t *testing.T, j queue.Job) string {
	t.Helper()
	var p struct {
		EnvelopeID string `json:"envelope_id"`
	}
	mustOK(t, json.Unmarshal(j.Payload, &p))
	return p.EnvelopeID
}

func deliverOnce(t *testing.T, sub Subscriber, opts Options) Delivery {
	t.Helper()
	opts.AllowPrivateNetworks, opts.AllowPlaintextAuth, opts.MaxAttempts = true, true, 3
	opts.Backoff = []time.Duration{time.Hour}
	store := NewMemoryStore()
	mgr := New(store, opts)
	ctx := context.Background()
	if sub.Secret == "" {
		sub.Secret = "shh"
	}
	saved, err := mgr.Subscribe(ctx, sub)
	mustOK(t, err)
	if n, err := mgr.Publish(ctx, "orders.created", []byte(`{"id":1}`)); err != nil || n != 1 {
		t.Fatalf("publish = %d, %v", n, err)
	}
	mgr.tick(ctx)
	ds, err := store.ListDeliveries(ctx, saved.ID, 0)
	if err != nil || len(ds) != 1 {
		t.Fatalf("deliveries = %v, %v", ds, err)
	}
	return ds[0]
}

type capture struct {
	mu   sync.Mutex
	reqs []captured
}

type captured struct {
	h    http.Header
	body []byte
}

func (c *capture) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reqs = append(c.reqs, captured{h: r.Header.Clone(), body: body})
		c.mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (c *capture) last(t *testing.T) captured {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.reqs) == 0 {
		t.Fatal("no delivery arrived")
	}
	return c.reqs[len(c.reqs)-1]
}

func (r captured) verifies(secret string) (primary, either bool) {
	ev, id := r.h.Get(EventHeader), r.h.Get(DeliveryIDHeader)
	return VerifyTimestamped(secret, r.h.Get(SignatureHeader), ev, id, r.body, 24*time.Hour),
		VerifyRequest(secret, r.h, ev, id, r.body, 24*time.Hour)
}

type headerCatcher struct {
	mu   sync.Mutex
	seen []http.Header
}

func (c *headerCatcher) handler(status int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.seen = append(c.seen, r.Header.Clone())
		c.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func (c *headerCatcher) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.seen)
}

func (c *headerCatcher) last(t *testing.T) http.Header {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) == 0 {
		t.Fatal("no request received")
	}
	return c.seen[len(c.seen)-1]
}

type stubQueue struct {
	mu   sync.Mutex
	jobs []queue.Job
	err  error
}

func (q *stubQueue) Enqueue(_ context.Context, job queue.Job) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	q.jobs = append(q.jobs, job)
	return nil
}
func (*stubQueue) Dequeue(context.Context, ...string) (queue.Job, error) {
	return queue.Job{}, queue.ErrNoJob
}
func (*stubQueue) Ack(context.Context, queue.Job) error  { return nil }
func (*stubQueue) Nack(context.Context, queue.Job) error { return nil }
func (*stubQueue) Close() error                          { return nil }
func (q *stubQueue) count() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.jobs)
}

type hookQueue struct {
	stubQueue
	onEnqueue func(queue.Job)
}

func (q *hookQueue) Enqueue(ctx context.Context, job queue.Job) error {
	if err := q.stubQueue.Enqueue(ctx, job); err != nil {
		return err
	}
	q.onEnqueue(job)
	return nil
}

type hangUpQueue struct {
	stubQueue
	hangUp context.CancelFunc
}

func (q *hangUpQueue) Enqueue(ctx context.Context, job queue.Job) error {
	defer q.hangUp()
	return q.stubQueue.Enqueue(ctx, job)
}

type storeOnly struct{ Store }

type unleasedStore struct{}

func (unleasedStore) AddSubscriber(context.Context, Subscriber) error            { return nil }
func (unleasedStore) GetSubscriber(context.Context, string) (*Subscriber, error) { return nil, nil }
func (unleasedStore) ListSubscribers(context.Context) ([]Subscriber, error)      { return nil, nil }
func (unleasedStore) DeleteSubscriber(context.Context, string) error             { return nil }
func (unleasedStore) AddDelivery(context.Context, Delivery) error                { return nil }
func (unleasedStore) UpdateDelivery(context.Context, Delivery) error             { return nil }
func (unleasedStore) ListDeliveries(context.Context, string, int) ([]Delivery, error) {
	return nil, nil
}
func (unleasedStore) DueDeliveries(context.Context, time.Time, int) ([]Delivery, error) {
	return nil, nil
}

type interleavingStore struct {
	*MemoryStore
	armed atomic.Bool
	write func(Subscriber)
}

func (s *interleavingStore) GetSubscriber(ctx context.Context, id string) (*Subscriber, error) {
	sub, err := s.MemoryStore.GetSubscriber(ctx, id)
	if sub != nil && s.armed.CompareAndSwap(true, false) {
		s.write(*sub)
	}
	return sub, err
}

type slowReceiverRT struct {
	mu     sync.Mutex
	clock  *time.Time
	step   time.Duration
	hookAt int
	hook   func()
	n      int
	byID   map[string]int
}

func (rt *slowReceiverRT) now() time.Time {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return *rt.clock
}

func (rt *slowReceiverRT) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.n++
	rt.byID[req.Header.Get(DeliveryIDHeader)]++
	*rt.clock = rt.clock.Add(rt.step)
	fire := rt.n == rt.hookAt && rt.hook != nil
	rt.mu.Unlock()
	if fire {
		rt.hook()
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

type safeLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeLogBuf) logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(args) == 0 {
		b.buf.WriteString(format)
	} else {
		fmt.Fprintf(&b.buf, format, args...)
	}
	b.buf.WriteByte('\n')
}

func (b *safeLogBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func exportLines(t *testing.T, app *framework.App, name string) int {
	t.Helper()
	dir := t.TempDir()
	mustOK(t, app.ExportData(context.Background(), dir))
	f, err := os.Open(filepath.Join(dir, name+".ndjson"))
	if err != nil {
		t.Errorf("export missing %s: %v", name, err)
		return 0
	}
	defer f.Close()
	n := 0
	for sc := bufio.NewScanner(f); sc.Scan(); {
		n++
	}
	return n
}

func execAll(t *testing.T, db *sql.DB, stmts []string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}
