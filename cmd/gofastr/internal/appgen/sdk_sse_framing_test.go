package appgen

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func TestSDKWatchPreservesSSEData(t *testing.T) {
	const stream = "\ufeffevent: bom\ndata: first\n\n" +
		": heartbeat\n\n" +
		"event: no-data\n\n" +
		"event: whitespace\ndata:   first  \ndata:\tsecond\t\n\n" +
		"event: multiline\ndata: first\ndata: second\n\n" +
		"event: empty\ndata:\n\n" +
		"event: blank-lines\ndata:\ndata: middle\ndata:\n\n" +
		"event: no-space\r\ndata:single\r\n\r\n" +
		"event: bare\ndata\n\n" +
		"event:  two \t\ndata: \ufeffkeep\n\n" +
		"event: ignored\nevent\ndata: reset\n\n" +
		"event: cr\rdata: left\rdata: right\r\revent: after\r\ndata: ok\n\n"
	want, err := json.Marshal([][2]string{
		{"bom", "first"},
		{"whitespace", "  first  \n\tsecond\t"},
		{"multiline", "first\nsecond"},
		{"empty", ""},
		{"blank-lines", "\nmiddle\n"},
		{"no-space", "single"},
		{"bare", ""},
		{" two \t", "\ufeffkeep"},
		{"", "reset"},
		{"cr", "left\nright"},
		{"after", "ok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/posts/_events" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte(stream))
	}))
	defer srv.Close()
	env := append(os.Environ(), "SSE_URL="+srv.URL, "SSE_WANT="+string(want))
	decls := bodyCapFixtureDecls()
	t.Run("go", func(t *testing.T) {
		dir := t.TempDir()
		clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/client\n\ngo 1.21\n")
		clitest.WriteTestFile(t, filepath.Join(dir, "client.go"), renderClient(decls))
		clitest.WriteTestFile(t, filepath.Join(dir, "sse_test.go"), clientSSEFramingTest)
		cmd := exec.Command("go", "test", "-count=1", ".")
		cmd.Dir = dir
		cmd.Env = append(env, "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated client: %v\n%s", err, out)
		}
	})
	t.Run("js", func(t *testing.T) {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node is not installed")
		}
		dir := t.TempDir()
		spec := sdkSpec{
			App: "app", SDKVersion: "0.0.0", GofastrVersion: "dev", Module: "local/app-sdk",
			Decls: decls, Entities: []cliEntity{buildEntityModel(decls[0], cliVerbs)},
		}
		for _, f := range renderSDKJSFiles(spec) {
			clitest.WriteTestFile(t, filepath.Join(dir, f.Name), f.Content)
		}
		clitest.WriteTestFile(t, filepath.Join(dir, "sse.mjs"), clientJSSSEFramingTest)
		cmd := exec.Command(node, "sse.mjs")
		cmd.Dir, cmd.Env = dir, env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated client: %v\n%s", err, out)
		}
	})
}

const clientSSEFramingTest = `package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestWatchPreservesSSEData(t *testing.T) {
	var want, got [][2]string
	if err := json.Unmarshal([]byte(os.Getenv("SSE_WANT")), &want); err != nil {
		t.Fatal(err)
	}
	err := NewClient(os.Getenv("SSE_URL"), nil).WatchPosts(context.Background(), func(event string, data []byte) error {
		got = append(got, [2]string{event, string(data)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("watch delivered %q, want %q", got, want)
	}
}

type sseResponse string

func (body sseResponse) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body: io.NopCloser(strings.NewReader(string(body))),
	}, nil
}

func TestWatchDiscardsIncompleteSSEEvent(t *testing.T) {
	const complete = "event: done\ndata: complete\n\n"
	for _, tc := range []struct {
		name, stream string
	}{
		{"partial-field", complete + "event: unfinished"},
		{"partial-data", complete + "data: received\ndata: partial"},
		{"no-blank-line", complete + "data: unfinished\r"},
		{"final-lone-cr", "event: done\rdata: complete\r\r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("http://example.test", &http.Client{Transport: sseResponse(tc.stream)})
			var got [][2]string
			err := client.WatchPosts(context.Background(), func(event string, data []byte) error {
				got = append(got, [2]string{event, string(data)})
				return nil
			})
			want := [][2]string{{"done", "complete"}}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("watch delivered %q and error %v, want %q and no error", got, err, want)
			}
		})
	}
}
`

const clientJSSSEFramingTest = `
import assert from "node:assert/strict";
import { Client } from "./client.js";
const client = new Client({ baseURL: process.env.SSE_URL });
const got = [];
await client.posts.watch((event, data) => { got.push([event, data]); });
const want = JSON.parse(process.env.SSE_WANT);
assert.deepEqual(got, want);

const bytes = new Uint8Array(await (await fetch(process.env.SSE_URL + "/posts/_events")).arrayBuffer());
let at = 0;
const body = new ReadableStream({
  pull(controller) {
    if (at === bytes.length) controller.close();
    else controller.enqueue(bytes.subarray(at, ++at));
  },
});
const fragmented = new Client({ baseURL: process.env.SSE_URL, fetch: async () => new Response(body) });
const fragmentedEvents = [];
await fragmented.posts.watch((event, data) => { fragmentedEvents.push([event, data]); });
assert.deepEqual(fragmentedEvents, want);
`
