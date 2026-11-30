package main

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
)

// host starts the demo's handlers behind a child peer and returns the host
// peer that calls them.
func host(t *testing.T) *moduleproto.Peer {
	t.Helper()
	toChild, fromHost := io.Pipe()
	toHost, fromChild := io.Pipe()
	childCodec, err := moduleproto.NewCodec(toChild, fromChild, moduleproto.DefaultMaxFrameBytes)
	if err != nil {
		t.Fatal(err)
	}
	hostCodec, err := moduleproto.NewCodec(toHost, fromHost, moduleproto.DefaultMaxFrameBytes)
	if err != nil {
		t.Fatal(err)
	}
	child := moduleproto.NewPeer(childCodec, moduleproto.RoleChild)
	if err := registerHandlers(child); err != nil {
		t.Fatal(err)
	}
	child.Start()
	h := moduleproto.NewPeer(hostCodec, moduleproto.RoleHost)
	h.Start()
	t.Cleanup(func() { h.Close(); child.Close() })
	return h
}

func call[T any](t *testing.T, p *moduleproto.Peer, method string, params any) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, err := p.Call(ctx, method, params)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func TestReadyWaitsOutTheDelay(t *testing.T) {
	cfg.readyDelayMs = 150
	t.Cleanup(func() { cfg.readyDelayMs = 0 })
	start := time.Now()
	if r := call[moduleproto.ReadyResult](t, host(t), moduleproto.MethodReady, moduleproto.ReadyParams{}); !r.Ready || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("ready %v after %v, want true after the 150 ms delay", r.Ready, time.Since(start))
	}
}

func TestExtraToolIsListedOnlyWhenAsked(t *testing.T) {
	for extra, want := range map[bool]int{false: 1, true: 2} {
		cfg.extraTool = extra
		got := call[moduleproto.ToolListResult](t, host(t), moduleproto.MethodToolList, struct{}{})
		if len(got.Tools) != want || got.Tools[0].ID != "ping" {
			t.Errorf("extra tool %v: listed %+v", extra, got.Tools)
		}
	}
	cfg.extraTool = false
}

func TestRefreshAnswersWithTheScreen(t *testing.T) {
	got := call[moduleproto.HTTPResponseResult](t, host(t), moduleproto.MethodHTTP, moduleproto.HTTPRequestParams{RouteID: "refresh", Method: "POST"})
	if got.Status != 200 || got.Body.Kind != moduleproto.BodyKindUINodeV1 {
		t.Fatalf("refresh answered %d %s", got.Status, got.Body.Kind)
	}
}
