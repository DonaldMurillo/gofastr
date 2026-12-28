package appgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/sdk"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// oaSDKFixture is a barcode API in gobarc's shape: JSON and binary
// answers, a binary upload, a bearer default and one apiKey operation,
// plus a Swashbuckle-style answer offering text/plain beside JSON, two
// springdoc-style */* answers (a schema and a binary string), and two
// operations whose optional parameters come before a required body.
const oaSDKFixture = `{
  "openapi": "3.1.0",
  "info": {"title": "barc", "version": "1.0.0"},
  "servers": [{"url": "https://barc.example.com/api"}],
  "security": [{"bearer": []}],
  "components": {
    "securitySchemes": {
      "bearer": {"type": "http", "scheme": "bearer"},
      "key": {"type": "apiKey", "in": "header", "name": "X-Barc-Key"}
    },
    "schemas": {
      "GenerateRequest": {
        "type": "object",
        "required": ["data", "symbology"],
        "properties": {
          "data": {"type": "string", "description": "the text to encode"},
          "symbology": {"type": "string", "enum": ["qr", "ean13"]},
          "scale": {"type": "integer"},
          "transparent": {"type": "boolean"},
          "size": {"$ref": "#/components/schemas/Size"}
        }
      },
      "Size": {"type": "object", "properties": {"width": {"type": "integer"}, "height": {"type": "integer"}}},
      "ValidateResult": {
        "type": "object",
        "required": ["valid"],
        "properties": {
          "valid": {"type": "boolean"},
          "errors": {"type": "array", "items": {"type": "string"}},
          "checksum": {"type": ["string", "null"]},
          "serial": {"type": "integer"},
          "meta": {"type": "object", "additionalProperties": {"type": "string"}},
          "extra": {}
        }
      }
    }
  },
  "paths": {
    "/generate": {
      "post": {
        "operationId": "generateBarcode",
        "summary": "Render one barcode",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/GenerateRequest"}}}},
        "responses": {"200": {"description": "image", "content": {"image/png": {}, "image/svg+xml": {}}}}
      }
    },
    "/validate": {
      "post": {
        "operationId": "validateData",
        "requestBody": {"content": {"application/json": {"schema": {
          "type": "object", "required": ["data"],
          "properties": {"data": {"type": "string"}, "symbology": {"type": "string"}}
        }}}},
        "responses": {"200": {"description": "ok", "content": {
          "application/json": {"schema": {"$ref": "#/components/schemas/ValidateResult"}},
          "text/json": {"schema": {"$ref": "#/components/schemas/ValidateResult"}},
          "text/plain": {"schema": {"$ref": "#/components/schemas/ValidateResult"}}
        }}}
      }
    },
    "/opt": {
      "post": {
        "operationId": "postOpt",
        "parameters": [{"name": "dryRun", "in": "query", "schema": {"type": "boolean"}}],
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Size"}}}},
        "responses": {"204": {"description": "done"}}
      }
    },
    "/upload": {
      "put": {
        "operationId": "uploadOpt",
        "parameters": [{"name": "name", "in": "query", "schema": {"type": "string"}}],
        "requestBody": {"required": true, "content": {"application/octet-stream": {}}},
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "integer"}}}}}
      }
    },
    "/spec/{symbology}": {
      "get": {
        "operationId": "getSpec",
        "parameters": [
          {"name": "symbology", "in": "path", "required": true, "schema": {"type": "string"}},
          {"name": "verbose", "in": "query", "schema": {"type": "boolean"}},
          {"name": "limit", "in": "query", "required": true, "schema": {"type": "integer"}},
          {"name": "tag", "in": "query", "schema": {"type": "array", "items": {"type": "string"}}},
          {"name": "fields", "in": "query", "style": "form", "explode": false, "schema": {"type": "array", "items": {"type": "string"}}},
          {"name": "X-Trace", "in": "header", "schema": {"type": "string"}}
        ],
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {
          "type": "object", "properties": {"name": {"type": "string"}, "lengths": {"type": "array", "items": {"type": "integer"}}}
        }}}}}
      }
    },
    "/decode": {
      "post": {
        "operationId": "decodeImage",
        "security": [{"key": []}],
        "requestBody": {"required": true, "content": {"image/png": {"schema": {"type": "string", "format": "binary"}}}},
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"type": "object", "properties": {"text": {"type": "string"}}}}}}}}
      }
    },
    "/batch": {
      "post": {
        "operationId": "batchZip",
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "array", "items": {"$ref": "#/components/schemas/GenerateRequest"}}}}},
        "responses": {"200": {"description": "zip", "content": {"application/zip": {}}}}
      }
    },
    "/pet": {
      "get": {
        "operationId": "getPet",
        "responses": {"200": {"description": "springdoc", "content": {"*/*": {"schema": {"$ref": "#/components/schemas/Size"}}}}}
      }
    },
    "/pet/photo": {
      "get": {
        "operationId": "getPetPhoto",
        "responses": {"200": {"description": "springdoc", "content": {"*/*": {"schema": {"type": "string", "format": "binary"}}}}}
      }
    },
    "/ping": {
      "delete": {"operationId": "ping", "responses": {"204": {"description": "gone"}}}
    }
  }
}`

// oaSDKGenerate writes doc as openapi.json in a fresh module directory and
// runs `gofastr generate sdk --from-openapi` there.
func oaSDKGenerate(t *testing.T, doc string, args ...string) string {
	t.Helper()
	dir := oaTempModule(t)
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "openapi.json"), []byte(doc), 0o644))
	RunGenerateSDK(append([]string{"--from-openapi=openapi.json", "--name=barc", "--module=example.com/barc-sdk", "--sdk-version=1.2.3"}, args...))
	return filepath.Join(dir, "gen", "sdk")
}

func oaSDKSpecFor(t *testing.T, doc string) (oaSDKSpec, error) {
	t.Helper()
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(doc), &m))
	return buildOpenAPISDKSpec(m, &SdkOptions{name: "barc", module: "example.com/barc-sdk", set: map[string]bool{}}, "openapi.json")
}

// The SDK writes the layout `generate sdk` writes for entities, and its
// manifest records the OpenAPI source and the document's hash in place
// of an entity list.
func TestOpenAPISDKLayoutAndManifest(t *testing.T) {
	out := oaSDKGenerate(t, oaSDKFixture)
	for _, f := range []string{"go/client.go", "go/operations.go", "go/go.mod", "go/README.md", "js/client.js", "js/client.d.ts", "js/README.md",
		"dist/" + sdk.GoArtifact, "dist/" + sdk.JSArtifact, "dist/" + sdk.JSTypesArtifact, "dist/" + sdk.ManifestFile} {
		assertPathExists(t, filepath.Join(out, f))
	}
	m, err := sdk.ReadManifest(os.DirFS(filepath.Join(out, "dist")))
	mustNoErr(t, err)
	want, err := sdk.OpenAPIHash([]byte(oaSDKFixture))
	mustNoErr(t, err)
	if m.Source != sdk.SourceOpenAPI || len(m.Entities) != 0 || m.SchemaHash != want || m.App != "barc" || m.SDKVersion != "1.2.3" {
		t.Fatalf("manifest: %+v, want the openapi source and hash %s", m, want)
	}
	if m.TokenHeader != "Authorization" || m.TokenPrefix != "Bearer " {
		t.Errorf("manifest token scheme %q %q, want the document's bearer scheme", m.TokenHeader, m.TokenPrefix)
	}
	if m.Artifacts["go"].Module != "example.com/barc-sdk" || len(m.Artifacts) != 3 {
		t.Errorf("artifacts: %+v", m.Artifacts)
	}
}

func TestOpenAPISDKAdditionalPropertyNameCollision(t *testing.T) {
	for _, tc := range []struct{ wire, member string }{
		{"additionalProperties", "AdditionalProperties"},
		{"marshalJSON", "MarshalJSON"},
		{"unmarshalJSON", "UnmarshalJSON"},
	} {
		t.Run(tc.wire, func(t *testing.T) {
			doc := oaSDKDoc(
				`{"/record":{"get":{"operationId":"getRecord","responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/RecordData"}}}}}}}}`,
				fmt.Sprintf(`{"schemas":{"RecordData":{"type":"object","properties":{%q:{"type":"string"}},"additionalProperties":true}}}`, tc.wire),
			)
			spec, err := oaSDKSpecFor(t, doc)
			mustNoErr(t, err)
			_, err = renderOASDKGoFiles(spec)
			assertErrContains(t, err, tc.wire, fmt.Sprintf("property %q of RecordData derives Go member %s, reserved for additionalProperties", tc.wire, tc.member))
		})
	}
}

func TestOpenAPISDKAdditionalPropertiesRoundTrip(t *testing.T) {
	out := oaSDKGenerate(t, `{
  "openapi": "3.1.0",
  "info": {"title":"Records", "version":"1"},
  "paths": {"/record": {
    "get": {"operationId":"getRecord", "responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/RecordData"}}}}}},
    "post": {"operationId":"postRecord", "requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/RecordData"}}}}, "responses":{"204":{"description":"saved"}}}
  }},
  "components": {"schemas":{"RecordData":{
    "type":"object",
    "properties":{
      "known":{"type":"string"},
      "node":{"$ref":"#/components/schemas/Node"},
      "flex":{"type":"object","properties":{"label":{"type":"string"},"optional":{"type":"string"}},"additionalProperties":true},
      "emptySchema":{"type":"object","properties":{"label":{"type":"string"}},"additionalProperties":{}},
      "merged":{"allOf":[{"$ref":"#/components/schemas/Identified"}],"properties":{"label":{"type":"string"}},"additionalProperties":true},
      "mergedTyped":{"$ref":"#/components/schemas/TypedExtras"},
      "mergedDictionary":{"$ref":"#/components/schemas/TypedDictionary"},
      "arrayExtras":{"type":"object","properties":{"label":{"type":"string"}},"additionalProperties":{"type":"array","items":{"type":["integer","null"]}}},
      "mapExtras":{"type":"object","properties":{"label":{"type":"string"}},"additionalProperties":{"type":"object","additionalProperties":{"type":["integer","null"]}}},
      "closed":{"type":"object","properties":{"label":{"type":"string"}},"additionalProperties":false},
      "implicit":{"type":"object","properties":{"label":{"type":"string"}}}
    },
    "additionalProperties":{"type":["integer","null"]}
  },"Identified":{"type":"object","properties":{"id":{"type":"string"}}},
  "TypedExtras":{"allOf":[{"$ref":"#/components/schemas/Identified"},{"$ref":"#/components/schemas/TypedDictionary"}]},
  "TypedDictionary":{"allOf":[{"type":"object","additionalProperties":{"type":["integer","null"]}},{"type":"object"}]},
  "Node":{
    "type":"object",
    "properties":{
      "next":{"$ref":"#/components/schemas/Node"},
      "children":{"type":"array","items":{"$ref":"#/components/schemas/Node"}},
      "links":{"type":"object","additionalProperties":{"$ref":"#/components/schemas/Node"}},
      "plain":{"type":"object","properties":{"back":{"$ref":"#/components/schemas/Node"}}}
    },
    "additionalProperties":{"$ref":"#/components/schemas/Node"}
  }}}
}`, "--no-archive")
	goDir := filepath.Join(out, "go")
	mustWriteFile(t, filepath.Join(goDir, "additional_test.go"), oaGoAdditionalProbe)
	cmd := exec.Command("go", "test", "-v", "-count=1", "./...")
	cmd.Dir = goDir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated SDK: %v\n%s", err, output)
	} else {
		t.Logf("generated SDK:\n%s", output)
	}
}

const oaGoAdditionalProbe = `package client_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"

	client "example.com/barc-sdk"
)

func TestRoundTrip(t *testing.T) {
	const common = "{\"known\":\"x\",\"count\":9007199254740993,\"missing\":null," +
		"\"flex\":{\"label\":\"y\",\"extra\":{\"n\":9007199254740993}},\"emptySchema\":{\"other\":[true,null]}," +
		"\"merged\":{\"id\":\"1\",\"label\":\"x\",\"extra\":1},\"mergedTyped\":{\"id\":\"2\",\"count\":3,\"missing\":null}," +
		"\"mergedDictionary\":{\"count\":4,\"missing\":null}," +
		"\"arrayExtras\":{\"label\":\"a\",\"extra\":[1,null]},\"mapExtras\":{\"label\":\"b\",\"extra\":{\"n\":null}},"
	const want = common + "\"closed\":{\"label\":\"z\"},\"implicit\":{\"label\":\"w\"}}"
	const response = common + "\"closed\":{\"label\":\"z\",\"ignored\":1},\"implicit\":{\"label\":\"w\",\"ignored\":2}}"
	post := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, response)
		case http.MethodPost:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			post <- string(body)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c := client.NewClient(srv.URL, nil)
	ctx := context.Background()
	record, err := c.GetRecord(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var _ map[string]json.RawMessage = record.MergedDictionary
	var _ map[string]json.RawMessage = record.AdditionalProperties
	if err := c.PostRecord(ctx, *record); err != nil {
		t.Fatal(err)
	}
	var got string
	select {
	case got = <-post:
	default:
		t.Fatal("generated client did not POST a body")
	}
	if !reflect.DeepEqual(jsonValues(t, got), jsonValues(t, want)) {
		t.Fatalf("POST body = %s, want %s", got, want)
	}
	t.Logf("POST body = %s", got)
}

func TestAdditionalPropertyNames(t *testing.T) {
	const want = "{\"label\":\"y\",\"Label\":42}"
	var flex client.RecordDataFlex
	if err := json.Unmarshal([]byte(want), &flex); err != nil {
		t.Fatal(err)
	}
	flex.AdditionalProperties["label"] = json.RawMessage("invalid JSON")
	flex.AdditionalProperties["optional"] = json.RawMessage("0")
	got, err := json.Marshal(flex)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(jsonValues(t, string(got)), jsonValues(t, want)) {
		t.Fatalf("marshaled %s, want %s", got, want)
	}

	var record client.RecordData
	if err := json.Unmarshal([]byte("{\"count\":\"unmodeled\"}"), &record); err != nil {
		t.Fatal(err)
	}
	if got := string(record.AdditionalProperties["count"]); got != "\"unmodeled\"" {
		t.Fatalf("additional property = %s, want raw JSON string", got)
	}
	if err := json.Unmarshal([]byte("{\"known\":42}"), &record); err == nil {
		t.Fatal("a number was accepted for a declared string")
	}
}

func TestRecursiveMixedObject(t *testing.T) {
	defer debug.SetMaxStack(debug.SetMaxStack(1 << 20))
	for _, tc := range []struct {
		name string
		link func(*client.Node)
	}{
		{"pointer", func(n *client.Node) { n.Next = n }},
		{"slice", func(n *client.Node) { n.Children = []client.Node{{}}; n.Children[0] = *n }},
		{"map", func(n *client.Node) { n.Links = map[string]client.Node{}; n.Links["loop"] = *n }},
		{"plain struct", func(n *client.Node) { n.Plain = &client.NodePlain{Back: n} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var node client.Node
			tc.link(&node)
			if _, err := json.Marshal(node); err == nil || !strings.Contains(err.Error(), "cycle") {
				t.Fatalf("json.Marshal error = %v, want cycle error", err)
			}
		})
	}

	leaf := &client.Node{}
	node := client.Node{
		Next: leaf,
		Plain: &client.NodePlain{Back: leaf},
		AdditionalProperties: map[string]json.RawMessage{"next": json.RawMessage("invalid JSON"), "extra": json.RawMessage("null")},
	}
	const want = "{\"next\":{},\"plain\":{\"back\":{}},\"extra\":null}"
	got, err := json.Marshal(node)
	if err != nil || !reflect.DeepEqual(jsonValues(t, string(got)), jsonValues(t, want)) {
		t.Fatalf("json.Marshal = %s, %v; want %s", got, err, want)
	}
}

func jsonValues(t *testing.T, body string) any {
	t.Helper()
	var obj any
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		t.Fatal(err)
	}
	return obj
}
`

func oaFuncs(t *testing.T, src string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "client.go", src, parser.ParseComments)
	mustNoErr(t, err, "parse")
	out := map[string]string{}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			out[fn.Name.Name] = src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset]
		}
	}
	return out
}

func TestOpenAPISDKClientIsTheCLIClient(t *testing.T) {
	spec, err := oaSDKSpecFor(t, oaSDKFixture)
	mustNoErr(t, err)
	files, err := renderOASDKGoFiles(spec)
	mustNoErr(t, err)
	cliSpec := spec.API
	cliSpec.Binary = "barc"
	cli := oaFuncs(t, renderCLISelfClient(cliSpec))
	sdk := oaFuncs(t, files[0].Content)
	for name, body := range cli {
		if sdk[name] != body {
			t.Errorf("%s differs between CLI and SDK client", name)
		}
	}
	for name := range sdk {
		if _, shared := cli[name]; !shared && name != "DoStream" && name != "Close" {
			t.Errorf("SDK client declares %s, which CLI client does not", name)
		}
	}
	if _, ok := sdk["DoStream"]; !ok {
		t.Error("SDK client has no DoStream")
	}
}

func TestOpenAPISDKClientBodiesBounded(t *testing.T) {
	spec, err := oaSDKSpecFor(t, oaSDKFixture)
	mustNoErr(t, err)
	files, err := renderOASDKGoFiles(spec)
	mustNoErr(t, err)
	src := files[0].Content
	streams := 0
	for i, line := range strings.Split(src, "\n") {
		if !strings.Contains(line, "resp.Body") {
			continue
		}
		switch trimmed := strings.TrimSpace(line); {
		case strings.Contains(line, "io.LimitReader(resp.Body,"), strings.Contains(line, "resp.Body.Close()"):
		case trimmed == `return &streamBody{ReadCloser: resp.Body, cancel: cancel}, resp.Header.Get("Content-Type"), nil`:
			streams++
		default:
			t.Errorf("SECURITY: SDK client touches resp.Body unbounded (line %d): %s", i+1, trimmed)
		}
	}
	if streams != 1 {
		t.Errorf("want one unread 2xx body (DoStream's), found %d", streams)
	}
	stream := oaFuncs(t, src)["DoStream"]
	refuse := strings.Index(stream, `return nil, "", statusError(resp)`)
	if refuse < 0 || refuse > strings.Index(stream, "return &streamBody{") || !strings.Contains(stream, "resp.StatusCode < 200 || resp.StatusCode >= 300") {
		t.Errorf("DoStream hands back body before refusing non-2xx:\n%s", stream)
	}
	assertNotContains(t, files[1].Content, "resp.Body", "io.ReadAll")
}

func TestOpenAPISDKNullableResults(t *testing.T) {
	for _, tc := range []struct{ name, schema, goType, tsType string }{
		{"array", `{"type":"array","items":{"$ref":"#/components/schemas/MaybeInt"}}`, "[]*int64", "Array<number | string | null>"},
		{"map", `{"type":"object","additionalProperties":{"oneOf":[{"type":"boolean"},{"type":"null"}]}}`, "map[string]*bool", "Record<string, boolean | null>"},
		{"nested", `{"type":"array","items":{"type":["array","null"],"items":{"type":"string"}}}`, "[][]string", "Array<Array<string> | null>"},
		{"object", `{"type":"array","items":{"type":["object","null"],"properties":{"id":{"type":"integer"}}}}`, "[]*ReadResponseItem", "Array<ReadResponseItem | null>"},
		{"scalar", `{"$ref":"#/components/schemas/MaybeInt"}`, "*int64", "number | string"},
		{"nonnullable", `{"type":"integer"}`, "int64", "number | string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := fmt.Sprintf(`{"openapi":"3.1.0","info":{"title":"Null","version":"1"},
				"components":{"schemas":{"MaybeInt":{"type":["integer","null"]}}},
				"paths":{"/data":{"get":{"operationId":"read","responses":{"200":{
					"description":"ok","content":{"application/json":{"schema":%s}}
				}}}}}}`, tc.schema)
			spec, err := oaSDKSpecFor(t, doc)
			mustNoErr(t, err)
			var generated strings.Builder
			renderOASDKMethod(&generated, spec.Ops[0])
			assertContains(t, generated.String(), "Read(ctx context.Context) ("+tc.goType+", error)", "var out "+tc.goType+"\n")
			assertContains(t, renderOASDKJSFiles(spec)[1].Content, "read(): Promise<"+tc.tsType+" | null>")
		})
	}
}

func runOAEchoNodeProbe(t *testing.T, clientJS string, buildProbe func(serverURL string) string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, `{"body":%q,"contentType":%q}`, body, r.Header.Get("Content-Type"))
	}))
	defer server.Close()
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "client.mjs"), clientJS)
	mustWriteFile(t, filepath.Join(dir, "probe.mjs"), buildProbe(server.URL))
	cmd := exec.Command(node, "probe.mjs")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

func checkNullableBodySchema(t *testing.T, schema string) {
	t.Helper()
	version := "3.0.3"
	if strings.Contains(schema, `"type":[`) {
		version = "3.1.0"
	}
	var paths []string
	for i, op := range []string{"required", "optional", "plainRequired", "plainOptional"} {
		s := schema
		if i >= 2 {
			s = `{"type":"string"}`
		}
		paths = append(paths, fmt.Sprintf(`"/%s":{"post":{"operationId":"%s","requestBody":{"required":%t,"content":{"application/json":{"schema":%s}}},"responses":{"204":{"description":"ok"}}}}`, op, op, i%2 == 0, s))
	}
	doc := fmt.Sprintf(`{"openapi":%q,"info":{"title":"Null","version":"1"},"components":{"schemas":{"Maybe":{"type":"string","nullable":true}}},"paths":{%s}}`, version, strings.Join(paths, ","))
	spec, err := oaSDKSpecFor(t, doc)
	mustNoErr(t, err)
	files := renderOASDKJSFiles(spec)
	t.Run("go", func(t *testing.T) {
		for _, op := range spec.Ops {
			var generated strings.Builder
			renderOASDKMethod(&generated, op)
			bodyType := "string"
			if !op.BodyRequired {
				bodyType = "*string"
			}
			assertContains(t, generated.String(), "body "+bodyType+") error")
		}
	})
	t.Run("types", func(t *testing.T) {
		assertContains(t, files[1].Content, "required(body: string | null)", "optional(body?: string | null)")
	})
	t.Run("wire", func(t *testing.T) {
		runOAEchoNodeProbe(t, files[0].Content, func(url string) string {
			return fmt.Sprintf(`import {Client} from './client.mjs';
import assert from 'node:assert/strict';
const client = new Client({baseURL: %q});
const seen = [];
const fetchImpl = client._fetch;
client._fetch = async (...args) => { const r = await fetchImpl(...args); seen.push(await r.clone().json()); return r; };
for (const method of ['required', 'optional']) {
  await client[method](null);
  assert.deepEqual(seen.at(-1), {body:'null', contentType:'application/json'});
  await client[method]('hello');
  assert.deepEqual(seen.at(-1), {body:'"hello"', contentType:'application/json'});
}
await client.optional(undefined);
assert.deepEqual(seen.at(-1), {body:'', contentType:''});
await assert.rejects(() => client.required(undefined), /request body is required/);
await client.plainOptional(null);
assert.deepEqual(seen.at(-1), {body:'', contentType:''});
await assert.rejects(() => client.plainRequired(null), /request body is required/);
`, url)
		})
	})
}

func TestOpenAPISDKNullableBody(t *testing.T) {
	for _, schema := range []string{`{"type":"string","nullable":true}`, `{"type":["string","null"]}`, `{"$ref":"#/components/schemas/Maybe"}`} {
		t.Run(schema, func(t *testing.T) { checkNullableBodySchema(t, schema) })
	}
}

func assertOASDKGoUnchanged(t *testing.T, spec oaSDKSpec) {
	t.Helper()
	goFiles, err := renderOASDKGoFiles(spec)
	mustNoErr(t, err)
	for i := range spec.Ops {
		spec.Ops[i].BodyNullable = false
	}
	unchanged, err := renderOASDKGoFiles(spec)
	mustNoErr(t, err)
	for i := range goFiles {
		if goFiles[i] != unchanged[i] {
			t.Errorf("Go output changed: %s", goFiles[i].Name)
		}
	}
}

func checkTypelessBodyCase(t *testing.T, version, schema string, nullable bool) {
	t.Helper()
	doc := fmt.Sprintf(`{"openapi":%q,"info":{"title":"Any","version":"1"},"components":{"schemas":{"Any":{},"A":{"type":"object","properties":{"a":{"type":"string"}}},"B":{"type":"object","properties":{"b":{"type":"string"}}}}},"paths":{`+
		`"/required":{"post":{"operationId":"required","requestBody":{"required":true,"content":{"application/json":{"schema":%s}}},"responses":{"204":{"description":"ok"}}}},`+
		`"/optional":{"post":{"operationId":"optional","requestBody":{"required":false,"content":{"application/json":{"schema":%s}}},"responses":{"204":{"description":"ok"}}}}}}`, version, schema, schema)
	spec, err := oaSDKSpecFor(t, doc)
	mustNoErr(t, err)
	files := renderOASDKJSFiles(spec)
	wantNullable := (version == "3.1.0" || version == "3.2.0") && nullable
	for _, op := range spec.Ops {
		if got := oaJSDescribe(op).BodyNullable; got != wantNullable {
			t.Errorf("%s descriptor bodyNullable=%v, want %v", op.JSName, got, wantNullable)
		}
	}
	assertNotContains(t, files[1].Content, "unknown | null")
	assertOASDKGoUnchanged(t, spec)
	runOAEchoNodeProbe(t, files[0].Content, func(url string) string {
		return fmt.Sprintf(`import {Client} from './client.mjs';
import assert from 'node:assert/strict';
const seen = [];
const client = new Client({baseURL: %q, fetch: async (...args) => {
  const r = await fetch(...args); seen.push(await r.clone().json()); return r;
}});
if (%t) {
  for (const name of ['required', 'optional']) {
    await client[name](null);
    assert.deepEqual(seen.at(-1), {body:'null', contentType:'application/json'});
  }
} else {
  await assert.rejects(() => client.required(null), /request body is required/);
  await client.optional(null);
  assert.deepEqual(seen.at(-1), {body:'', contentType:''});
}
await client.optional(undefined);
assert.deepEqual(seen.at(-1), {body:'', contentType:''});
await assert.rejects(() => client.required(undefined), /request body is required/);
await client.required({name:'ok'});
assert.deepEqual(seen.at(-1), {body:'{"name":"ok"}', contentType:'application/json'});
`, url, wantNullable)
	})
}

func TestOpenAPISDKTypelessBody(t *testing.T) {
	cases := []struct {
		schema   string
		nullable bool
	}{
		{`{}`, true},
		{`{"description":"Any JSON value"}`, true},
		{`{"contentMediaType":"application/json"}`, true},
		{`{"contentEncoding":"base64","contentSchema":false,"$id":"https://example.com/any","$schema":"https://json-schema.org/draft/2020-12/schema","$anchor":"any","$dynamicAnchor":"anyDynamic","$defs":{"Never":false},"$comment":"Any value","unevaluatedProperties":false,"unevaluatedItems":false}`, true},
		{`{"$ref":"#/components/schemas/Any"}`, true},
		{`{"properties":{"name":{"type":"string"}}}`, true},
		{`{"oneOf":[{"$ref":"#/components/schemas/A"},{"$ref":"#/components/schemas/B"}]}`, false},
		{`{"anyOf":[{"$ref":"#/components/schemas/A"},{"$ref":"#/components/schemas/B"}]}`, false},
		{`{"allOf":[{"properties":{"name":{"type":"string"}}}]}`, false},
		{`{"enum":["ok"]}`, false},
		{`{"const":"ok"}`, false},
		{`{"not":{"type":"null"}}`, false},
		{`{"if":{"type":"null"},"then":false}`, false},
		{`{"$ref":"#/components/schemas/Any","if":{"type":"null"},"then":false}`, false},
		{`{"dependentSchemas":{"name":false}}`, false},
		{`{"unknownKeyword":true}`, false},
		{`{"title":"Any","x-custom":true,"minLength":3,"items":false}`, true},
	}
	for _, version := range []string{"3.0", "3.0.3", "3.1.0", "3.2.0"} {
		for _, tc := range cases {
			t.Run(version+"/"+tc.schema, func(t *testing.T) {
				checkTypelessBodyCase(t, version, tc.schema, tc.nullable)
			})
		}
	}
}

// oaWireRequest is one request the fixture API saw.
type oaWireRequest struct {
	Method, Path, Query, Auth, Key, Trace, ContentType, Accept string
	Body                                                       string
}

// oaWireServer answers the oaSDKFixture operations under /api, and under
// /big/api with bodies past the 1 MiB cap. Under /slow a body takes a
// second to arrive, under /slowerr a 500's body does, and under /slowhead
// the headers do; under /fail every
// operation answers 500. A request under /redir is
// redirected to /followed, which records that a client followed it.
func oaWireServer(t *testing.T) (*httptest.Server, func() []oaWireRequest) {
	h, seen := oaWireHandler()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, seen
}

func oaWirePrefixResponse(w http.ResponseWriter, r *http.Request, path string) bool {
	switch {
	case strings.HasPrefix(path, "/slowhead/"):
		time.Sleep(700 * time.Millisecond)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNG!"))
	case strings.HasPrefix(path, "/nullres/"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
	case strings.HasPrefix(path, "/slowerr/"):
		w.WriteHeader(http.StatusInternalServerError)
		for range 4 {
			_, _ = w.Write([]byte("error "))
			w.(http.Flusher).Flush()
			time.Sleep(250 * time.Millisecond)
		}
	case strings.HasPrefix(path, "/slow/"):
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		for range 4 {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 1024))
			w.(http.Flusher).Flush()
			time.Sleep(250 * time.Millisecond)
		}
	case strings.HasPrefix(path, "/fail/"):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"render failed"}`))
	case strings.HasPrefix(path, "/redir/"):
		http.Redirect(w, r, "/followed", http.StatusTemporaryRedirect)
	default:
		return false
	}
	return true
}

func oaWireAPIResponse(w http.ResponseWriter, r *http.Request, path string, body []byte, big bool) {
	switch {
	case path == "/api/generate" || path == "/api/batch":
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(bytes.Repeat([]byte("PNG!"), 512<<10))
	case path == "/api/validate":
		w.Header().Set("Content-Type", "application/json")
		if len(body) == 0 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":"data is required"}`))
			return
		}
		if big {
			_, _ = w.Write([]byte(`{"valid":true,"extra":"` + strings.Repeat("x", 1<<20) + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"valid":true,"serial":9007199254740993,"checksum":null,"meta":{"a":"b"},"extra":{"k":[1,2.50]}}`))
	case path == "/api/decode":
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"text":"hi"}]`))
	case path == "/api/ping":
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/api/spec/"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"qr","lengths":[1,9007199254740993]}`))
	default:
		http.NotFound(w, r)
	}
}

func oaWireHandler() (http.Handler, func() []oaWireRequest) {
	var mu sync.Mutex
	var seen []oaWireRequest
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, oaWireRequest{
			Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery,
			Auth: r.Header.Get("Authorization"), Key: r.Header.Get("X-Barc-Key"), Trace: r.Header.Get("X-Trace"),
			ContentType: r.Header.Get("Content-Type"), Accept: r.Header.Get("Accept"), Body: string(body),
		})
		mu.Unlock()
		big := strings.HasPrefix(r.URL.Path, "/big/")
		path := strings.TrimPrefix(r.URL.Path, "/big")
		if oaWirePrefixResponse(w, r, path) {
			return
		}
		oaWireAPIResponse(w, r, path, body, big)
	})
	return h, func() []oaWireRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]oaWireRequest(nil), seen...)
	}
}

// oaGoWireProbe exercises every fixture operation through the generated
// Go SDK; it runs as a test inside the generated module.
const oaGoWireProbe = `package client_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	client "example.com/barc-sdk"
)

func TestWire(t *testing.T) {
	ctx := context.Background()
	base := os.Getenv("BARC_URL")
	c := client.NewClient(base+client.APIPrefix, nil)
	c.Token = "tok-1"

	rc, err := c.GenerateBarcode(ctx, client.GenerateRequest{Data: "x", Symbology: "qr"})
	if err != nil {
		t.Fatalf("GenerateBarcode: %v", err)
	}
	n, err := io.Copy(io.Discard, rc)
	rc.Close()
	if err != nil || n != 2<<20 {
		t.Fatalf("GenerateBarcode streamed %d bytes (%v), want the whole 2 MiB image", n, err)
	}

	v, err := c.ValidateData(ctx, &client.ValidateDataRequest{Data: "d"})
	if err != nil {
		t.Fatalf("ValidateData: %v", err)
	}
	if !v.Valid || v.Serial == nil || *v.Serial != 9007199254740993 || v.Checksum != nil || v.Meta["a"] != "b" || string(v.Extra) != "{\"k\":[1,2.50]}" {
		t.Fatalf("ValidateData decoded %+v", v)
	}

	trace := "t-1"
	s, err := c.GetSpec(ctx, client.GetSpecParams{Symbology: "qr/x", Limit: 0, Tag: []string{"a", "b"}, Fields: []string{"x,y", "z"}, XTrace: &trace})
	if err != nil {
		t.Fatalf("GetSpec: %v", err)
	}
	if s.Name == nil || *s.Name != "qr" || len(s.Lengths) != 2 || s.Lengths[1] != 9007199254740993 {
		t.Fatalf("GetSpec decoded %+v", s)
	}

	items, err := c.DecodeImage(ctx, bytes.NewReader([]byte("PNG")))
	if err != nil || len(items) != 1 || items[0].Text == nil || *items[0].Text != "hi" {
		t.Fatalf("DecodeImage: %+v %v", items, err)
	}

	if err := c.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	var apiErr *client.APIError
	if _, err := c.ValidateData(ctx, nil); !errors.As(err, &apiErr) || apiErr.Status != 422 || !strings.Contains(string(apiErr.Body), "data is required") {
		t.Fatalf("ValidateData(nil): %v, want the 422 as *APIError", err)
	}

	failing := client.NewClient(base+"/fail"+client.APIPrefix, nil)
	if rc, err := failing.GenerateBarcode(ctx, client.GenerateRequest{Data: "x", Symbology: "qr"}); !errors.As(err, &apiErr) || apiErr.Status != 500 || rc != nil {
		t.Fatalf("a binary operation answering 500: %v, want the 500 as *APIError and no body", err)
	}

	redir := client.NewClient(base+"/redir"+client.APIPrefix, nil)
	redir.Token = "tok-1"
	if err := redir.Ping(ctx); !errors.As(err, &apiErr) || apiErr.Status != 307 {
		t.Fatalf("a redirect: %v, want the 307 as *APIError", err)
	}

	if d := client.NewClient(base, nil).HTTP.Timeout; d != 30*time.Second {
		t.Fatalf("the default client's timeout is %s, want 30s", d)
	}
	short := &http.Client{Timeout: 300 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	slow := client.NewClient(base+"/slow"+client.APIPrefix, short)
	rc, err = slow.BatchZip(ctx, nil)
	if err != nil {
		t.Fatalf("BatchZip on a slow body: %v", err)
	}
	n, err = io.Copy(io.Discard, rc)
	rc.Close()
	if err != nil || n != 4096 {
		t.Fatalf("a stream slower than Client.Timeout read %d bytes (%v), want all 4096: the timeout bounds the headers, not the download", n, err)
	}
	if _, err := slow.ValidateData(ctx, &client.ValidateDataRequest{Data: "d"}); err == nil {
		t.Fatal("a buffered JSON call outlived Client.Timeout")
	}
	if _, err := client.NewClient(base+"/slowhead"+client.APIPrefix, short).BatchZip(ctx, nil); err == nil || !strings.Contains(err.Error(), "no response headers within 300ms") {
		t.Fatalf("a stream whose headers outlive Client.Timeout: %v, want the header timeout", err)
	}

	start := time.Now()
	if _, err := client.NewClient(base+"/slowerr"+client.APIPrefix, short).BatchZip(ctx, nil); err == nil || time.Since(start) > 800*time.Millisecond {
		t.Fatalf("a 500 whose body trickles: %v after %s, want an error within Client.Timeout", err, time.Since(start))
	}

	if v, err := client.NewClient(base+"/nullres"+client.APIPrefix, nil).ValidateData(ctx, &client.ValidateDataRequest{Data: "d"}); err != nil || v != nil {
		t.Fatalf("a null answer: %+v %v, want nil", v, err)
	}

	big := client.NewClient(base+"/big"+client.APIPrefix, nil)
	if _, err := big.ValidateData(ctx, &client.ValidateDataRequest{Data: "d"}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("a JSON answer past the cap: %v, want the cap error", err)
	}
}
`

// The generated Go SDK compiles, passes go vet, and calls every fixture
// operation the way the document describes: typed JSON bodies and
// results with exact integers, a streamed binary answer past the JSON
// cap, path, query and header parameters, a binary upload under the
// apiKey scheme one operation names, and the bearer token elsewhere.
func TestOpenAPISDKGoWire(t *testing.T) {
	out := oaSDKGenerate(t, oaSDKFixture)
	srv, seen := oaWireServer(t)
	goDir := filepath.Join(out, "go")
	mustNoErr(t, os.WriteFile(filepath.Join(goDir, "wire_test.go"), []byte(oaGoWireProbe), 0o644))
	for _, args := range [][]string{{"vet", "./..."}, {"test", "-count=1", "./..."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir = goDir
		cmd.Env = append(os.Environ(), "BARC_URL="+srv.URL, "GOFLAGS=-mod=mod", "GOPROXY=off")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s over the generated SDK: %v\n%s", strings.Join(args, " "), err, output)
		}
	}
	checkOAWire(t, "the Go SDK", seen())
}

// checkOAWire checks the first request each fixture operation sent.
func checkOAWire(t *testing.T, who string, seen []oaWireRequest) {
	t.Helper()
	byPath := map[string]oaWireRequest{}
	for _, r := range seen {
		if r.Accept == "*/*" {
			r.Accept = "" // fetch's own default: the client sent none
		}
		if _, dup := byPath[r.Path]; !dup {
			byPath[r.Path] = r
		}
	}
	checks := []struct {
		path string
		want oaWireRequest
	}{
		{"/api/generate", oaWireRequest{Method: "POST", Auth: "Bearer tok-1", ContentType: "application/json", Accept: "image/png, image/svg+xml", Body: `{"data":"x","symbology":"qr"}`}},
		{"/api/validate", oaWireRequest{Method: "POST", Auth: "Bearer tok-1", ContentType: "application/json", Accept: "application/json", Body: `{"data":"d"}`}},
		{"/api/spec/qr%2Fx", oaWireRequest{Method: "GET", Auth: "Bearer tok-1", Query: "limit=0&tag=a&tag=b&fields=x%2Cy,z", Trace: "t-1", Accept: "application/json"}},
		{"/api/decode", oaWireRequest{Method: "POST", Key: "tok-1", ContentType: "image/png", Accept: "application/json", Body: "PNG"}},
		{"/api/ping", oaWireRequest{Method: "DELETE", Auth: "Bearer tok-1"}},
	}
	for _, c := range checks {
		got, ok := byPath[c.path]
		c.want.Path = c.path
		if !ok || got != c.want {
			t.Errorf("%s %s: got %+v, want %+v", who, c.path, got, c.want)
		}
	}
	if _, followed := byPath["/followed"]; followed {
		t.Errorf("%s followed a redirect, re-sending the token", who)
	}
}

// oaJSWireProbe exercises every fixture operation through the generated
// client.js in a browser and reports what each returned or threw.
const oaJSWireProbe = `(async () => {
  const { Client, APIPrefix, ApiError } = await import('/client.js');
  const api = new Client({ baseURL: location.origin + APIPrefix, token: 'tok-1' });
  const out = {};
  const img = await api.generateBarcode({ data: 'x', symbology: 'qr' });
  out.img = [img instanceof Blob, img.size, img.type];
  const v = await api.validateData({ data: 'd' });
  out.v = [v.valid, typeof v.serial, String(v.serial), v.checksum];
  const s = await api.getSpec({ symbology: 'qr/x', limit: 0, tag: ['a', 'b'], fields: ['x,y', 'z'], 'X-Trace': 't-1' });
  out.s = [s.name, String(s.lengths[1])];
  const items = await api.decodeImage(new Blob(['PNG'], { type: 'image/png' }));
  out.items = items[0].text;
  out.ping = await api.ping();
  const fail = async (f) => { try { await f(); return 'resolved'; } catch (e) { return [e instanceof ApiError ? 'ApiError' : e.name, e.status ?? null, /exceeded/.test(String(e.body))]; } };
  out.err = await fail(() => api.validateData());
  out.blobCap = await fail(() => new Client({ baseURL: location.origin + APIPrefix, maxBlobBytes: 1024 }).generateBarcode({ data: 'x', symbology: 'qr' }));
  out.jsonCap = await fail(() => new Client({ baseURL: location.origin + '/big' + APIPrefix }).validateData({ data: 'd' }));
  out.blobErr = await fail(() => new Client({ baseURL: location.origin + '/fail' + APIPrefix }).generateBarcode({ data: 'x', symbology: 'qr' }));
  out.redirect = await fail(() => new Client({ baseURL: location.origin + '/redir' + APIPrefix, token: 'tok-1' }).ping());
  out.required = await fail(() => api.getSpec({ symbology: 'qr' }));
  window.__result = JSON.stringify(out);
})().catch((e) => { window.__result = 'fatal: ' + String(e); }); true`

// The generated client.js calls every fixture operation the way the Go
// SDK does on the wire, resolves a binary answer to a Blob carrying its
// Content-Type, keeps an integer past 2^53 exact, and throws ApiError
// for a non-2xx answer, a redirect, and a body past either cap.
func TestOpenAPISDKJSWireBrowser(t *testing.T) {
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	out := oaSDKGenerate(t, oaSDKFixture)
	clientJS, err := os.ReadFile(filepath.Join(out, "js", "client.js"))
	mustNoErr(t, err)
	api, seen := oaWireHandler()
	mux := http.NewServeMux()
	mux.HandleFunc("/client.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(clientJS)
	})
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<!doctype html><title>harness</title><body>harness</body>")
	})
	mux.Handle("/", api)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	var got string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](oaJSWireProbe),
		chromedp.Poll[chromedp.Void](`!!window.__result`, chromedp.WithPollingTimeout(15*time.Second)),
		chromedptest.EvalInto(`window.__result`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	want := `{"img":[true,2097152,"image/png"],"v":[true,"string","9007199254740993",null],"s":["qr","9007199254740993"],` +
		`"items":"hi","ping":null,"err":["ApiError",422,false],"blobCap":["ApiError",200,true],"jsonCap":["ApiError",200,true],` +
		`"blobErr":["ApiError",500,false],"redirect":["ApiError",0,false],"required":["TypeError",null,false]}`
	if got != want {
		t.Fatalf("client.js results\n got %s\nwant %s", got, want)
	}
	checkOAWire(t, "client.js", seen())
}

func TestOpenAPISDKJSOwnParams(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out := oaSDKGenerate(t, oaSDKDoc(`{
		"/optional": {"get": {
			"operationId": "getOptional",
			"parameters": [
				{"name": "toString", "in": "query", "schema": {"type": "string"}},
				{"name": "valueOf", "in": "header", "schema": {"type": "string"}}
			],
			"responses": {"204": {"description": "done"}}
		}},
		"/required": {"get": {
			"operationId": "getRequired",
			"parameters": [{"name": "toString", "in": "query", "required": true, "schema": {"type": "string"}}],
			"responses": {"204": {"description": "done"}}
		}}
	}`), "--target=js")
	dir := filepath.Join(out, "js")
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"type":"module"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const probe = `
import assert from "node:assert/strict";
import { Client } from "./client.js";

Object.hasOwn = undefined; // Older browsers lack this API.
const requests = [];
const client = new Client({ baseURL: "https://fixture.invalid", fetch: async (url, { headers }) => {
  const { pathname, searchParams } = new URL(url);
  requests.push([pathname, [...searchParams], headers]);
  // Node 22's Response constructor uses the disabled Object.hasOwn.
  return { status: 204, body: null };
}});
const inherited = Object.create({ toString: "prototype query", valueOf: "prototype header" });
await client.getOptional();
await client.getOptional(inherited);
await client.getOptional(Object.assign(Object.create(null), { toString: "own + query", valueOf: "own header" }));
assert.deepEqual(requests, [
  ["/optional", [], {}],
  ["/optional", [], {}],
  ["/optional", [["toString", "own + query"]], { valueOf: "own header" }],
]);

await assert.rejects(client.getRequired(inherited), { name: "TypeError", message: "getRequired: parameter toString is required" });
assert.equal(requests.length, 3);
`
	cmd := exec.CommandContext(t.Context(), node, "--input-type=module", "--eval", probe)
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, output)
	}
}

func mustDecodeJSONMap(t *testing.T, doc string) map[string]any {
	t.Helper()
	var m map[string]any
	mustNoErr(t, json.Unmarshal([]byte(doc), &m))
	return m
}

// oaSDKDoc wraps paths (and optional components) in a minimal document.
func oaSDKDoc(paths string, components ...string) string {
	doc := `{"openapi":"3.1.0","paths":` + paths
	if len(components) > 0 {
		doc += `,"components":` + components[0]
	}
	return doc + "}"
}

// The SDK refuses what the --from-openapi CLI refuses, through the same
// walk, and the names an SDK cannot declare. Nothing is renamed.
func TestOpenAPISDKRefusals(t *testing.T) {
	cases := []struct {
		name, doc, want string
	}{
		{"missing operationId", oaSDKDoc(`{"/x":{"get":{}}}`), "missing operationId"},
		{"duplicate Go name", oaSDKDoc(`{"/a":{"get":{"operationId":"list_1"}},"/b":{"get":{"operationId":"list1"}}}`), "both derive the Go name List1"},
		{"duplicate operationId", oaSDKDoc(`{"/a":{"get":{"operationId":"getPet"}},"/b":{"get":{"operationId":"getPet"}}}`), "operationIds must be unique"},
		{"unsupported style", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"q","in":"query","style":"deepObject","schema":{"type":"string"}}]}}}`), `style "deepObject"`},
		{"cookie parameter", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"s","in":"cookie","schema":{"type":"string"}}]}}}`), "cookie parameter"},
		{"external ref in a parameter", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"$ref":"other.json#/p"}]}}}`), "external $ref"},
		{"external ref in a request body", oaSDKDoc(`{"/a":{"post":{"operationId":"a","requestBody":{"content":{"application/json":{"schema":{"$ref":"other.json#/S"}}}}}}}`), "external $ref"},
		{"external ref in a response", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"https://x.example/s.json"}}}}}}}}`), "external $ref"},
		{"external ref in a property", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{"p":{"$ref":"other.json#/P"}}}}}}}}}}`), "external $ref"},
		{"non-string ref in a response", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":7}}}}}}}}`), "$ref: want a string"},
		{"non-string ref in a property", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{"p":{"$ref":7}}}}}}}}}}`), "$ref: want a string"},
		{"non-string ref in a component", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/S"}}}}}}}}`, `{"schemas":{"S":{"type":"object","properties":{"items":{"type":"array","items":{"$ref":true}}}}}}`), "$ref: want a string"},
		{"Go client member", oaSDKDoc(`{"/a":{"get":{"operationId":"do"}}}`), "Client.Do"},
		{"JS client member", oaSDKDoc(`{"/a":{"get":{"operationId":"_send"}}}`), "client.js method _send"},
		{"JS object member", oaSDKDoc(`{"/a":{"get":{"operationId":"toString"}}}`), "client.js method toString"},
		{"thenable", oaSDKDoc(`{"/a":{"get":{"operationId":"then"}}}`), "client.js method then"},
		{"reserved type name", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Client"}}}}}}}}`,
			`{"schemas":{"Client":{"type":"object","properties":{"id":{"type":"string"}}}}}`), "type name Client"},
		{"type name taken twice", oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{"x":{"type":"string"}}}}}}}}},"/b":{"get":{"operationId":"b","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/AResponse"}}}}}}}}`,
			`{"schemas":{"AResponse":{"type":"object","properties":{"y":{"type":"string"}}}}}`), "type name AResponse"},
		{"parameter fields collide", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"pet_id","in":"query","schema":{"type":"string"}},{"name":"petId","in":"header","schema":{"type":"string"}}]}}}`), "Go field PetId"},
		{"parameter without a field name", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"@q","in":"query","schema":{"type":"string"}}]}}}`), "does not derive a Go field name"},
		{"swagger 2", `{"swagger":"2.0","paths":{}}`, "Swagger"},
		{"object parameter", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"q","in":"query","schema":{"type":"object","properties":{"x":{"type":"string"}}}}]}}}`), "only scalars and arrays of strings are sent as parameters"},
		{"array of integers", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"q","in":"query","schema":{"type":"array","items":{"type":"integer"}}}]}}}`), "only arrays of strings are sent as repeated parameters"},
		{"unknown in", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"q","in":"body","schema":{"type":"string"}}]}}}`), "the SDK sends path, query or header parameters"},
		{"form body", oaSDKDoc(`{"/a":{"post":{"operationId":"a","requestBody":{"content":{"application/x-www-form-urlencoded":{"schema":{"type":"object"}}}}}}}`), "the SDK sends application/json and binary"},
		{"text body", oaSDKDoc(`{"/a":{"post":{"operationId":"a","requestBody":{"content":{"text/plain":{"schema":{"type":"string"}}}}}}}`), "the SDK sends application/json and binary"},
		{"header name", oaSDKDoc(`{"/a":{"get":{"operationId":"a","parameters":[{"name":"X(1)","in":"header","schema":{"type":"string"}}]}}}`), "is not a plain header name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := oaSDKSpecFor(t, tc.doc)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// The refusals that only a command line needs stay out of the SDK: a
// command word the CLI reserves, a parameter named like a CLI flag, and
// terminal-control bytes in a summary or description (the SDK folds them
// out of its comments; the CLI prints them in --help) are fine.
func TestOpenAPISDKSkipsCLIOnlyRefusals(t *testing.T) {
	doc := oaSDKDoc(`{"/login":{"post":{"operationId":"login","summary":"sign in\u001b[2J now","parameters":[{"name":"token","in":"query","description":"the\u001b]0;x\u0007 token","schema":{"type":"string"}},{"name":"url","in":"header","schema":{"type":"string"}}]}}}`)
	spec, err := oaSDKSpecFor(t, doc)
	mustNoErr(t, err)
	files, err := renderOASDKGoFiles(spec)
	mustNoErr(t, err)
	js := renderOASDKJSFiles(spec)
	for _, f := range append(files, js...) {
		if strings.ContainsAny(f.Content, "\x1b\x07") {
			t.Errorf("%s carries the summary's or description's control bytes", f.Name)
		}
	}
	if len(spec.Ops) != 1 || spec.Ops[0].GoName != "Login" || spec.Ops[0].QueryFields[0] != "Token" || spec.Ops[0].HeaderFields[0] != "Url" {
		t.Fatalf("ops: %+v", spec.Ops)
	}
	if _, err := BuildOpenAPICLISpec(mustDecodeJSONMap(t, doc), CliOptions{Binary: "x", FromOpenAPI: "openapi.json"}, "c"); err == nil {
		t.Fatal("the CLI accepted the reserved command login")
	}
}

// An object whose property names cannot all be Go fields is typed as raw
// JSON, in both SDKs, so no property is dropped or renamed.
func TestOpenAPISDKUnnameableObjectIsRaw(t *testing.T) {
	doc := oaSDKDoc(`{"/a":{"get":{"operationId":"getThing","responses":{"200":{"description":"ok","content":{"application/ld+json":{"schema":{"type":"object","properties":{"@type":{"type":"string"},"id":{"type":"string"}}}}}}}}}}`)
	spec, err := oaSDKSpecFor(t, doc)
	mustNoErr(t, err)
	op := spec.Ops[0]
	if op.Result != "json" || op.ResultType.Kind != "raw" || op.ResultType.goExpr() != "json.RawMessage" || op.ResultType.tsExpr() != "unknown" {
		t.Fatalf("result %s %+v, want raw JSON", op.Result, op.ResultType)
	}
}

// A response that offers a JSON media type is typed from it, whatever
// else it offers, and asks for JSON; one with none is binary and asks for
// its types; no 2xx content is no result and sends no Accept.
func TestOpenAPISDKResponseKinds(t *testing.T) {
	spec, err := oaSDKSpecFor(t, oaSDKFixture)
	mustNoErr(t, err)
	want := map[string][2]string{
		"BatchZip": {"binary", "application/zip"}, "DecodeImage": {"json", "application/json"},
		"GenerateBarcode": {"binary", "image/png, image/svg+xml"}, "GetSpec": {"json", "application/json"},
		"Ping": {"", ""}, "PostOpt": {"", ""}, "UploadOpt": {"json", "application/json"},
		"GetPet": {"json", "application/json"}, "GetPetPhoto": {"binary", "*/*"},
		"ValidateData": {"json", "application/json"},
	}
	for _, op := range spec.Ops {
		if got := [2]string{op.Result, op.Accept}; got != want[op.GoName] {
			t.Errorf("%s: result and Accept %q, want %q", op.GoName, got, want[op.GoName])
		}
	}
	if v := spec.Ops[slices.IndexFunc(spec.Ops, func(op oaSDKOp) bool { return op.GoName == "ValidateData" })]; v.ResultType.Name != "ValidateResult" {
		t.Errorf("ValidateData beside text/plain: result %+v, want the typed ValidateResult", v.ResultType)
	}
}

// A settings entry's from_openapi names a file in the project; it takes
// no entity selection, and `gofastr generate --config` runs it through
// the registered sdk generator.
func TestOpenAPISDKSettingsEntry(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  map[string]any
		want string
	}{
		{"url", map[string]any{"from_openapi": "https://x.example/openapi.json"}, "must be a file in the project"},
		{"only", map[string]any{"from_openapi": "api/openapi.json", "only": []any{"posts"}}, "only and exclude select entities"},
		{"empty", map[string]any{"from_openapi": ""}, "config.from_openapi must be a non-empty string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeSDKEntry(0, codegen.GeneratorConfig{Name: "sdk", Config: tc.cfg})
			assertErrContains(t, err, tc.name, tc.want)
		})
	}
	dir := oaTempModule(t)
	clitest.WriteFileAll(t, filepath.Join(dir, "api", "openapi.json"), oaSDKFixture)
	files, err := sdkGenerator{}.Generate(t.Context(), &codegen.Context{ProjectDir: dir}, codegen.GeneratorConfig{
		Name: "sdk", Config: map[string]any{"from_openapi": "api/openapi.json", "module": "github.com/me/app-sdk"},
	})
	mustNoErr(t, err)
	byPath := map[string]string{}
	for _, f := range files {
		byPath[f.Path] = f.Content
	}
	assertContains(t, byPath["go/go.mod"], "module github.com/me/app-sdk")
	assertContains(t, byPath["dist/manifest.json"], `"source": "openapi"`)

	clitest.WriteSettings(t, dir, "codegen:\n  generators:\n    - name: sdk\n      output: apisdk\n      config:\n        from_openapi: api/openapi.json\n        module: github.com/me/app-sdk\n")
	opts := SdkOptions{set: map[string]bool{}}
	mustNoErr(t, ApplySDKConfigDefaults(&opts))
	if opts.fromOpenAPI != "api/openapi.json" || opts.module != "github.com/me/app-sdk" || opts.OutDir != "gen/apisdk" {
		t.Fatalf("settings defaults: %+v", opts)
	}
}

// oaRecursiveDoc refers to components inside themselves: a map of
// itself, a list of itself, an object through an unnameable component,
// and a struct through its own property.
const oaRecursiveDoc = `{"openapi":"3.1.0",
  "components":{"schemas":{
    "Json":{"type":"object","additionalProperties":{"$ref":"#/components/schemas/Json"}},
    "Node":{"type":"array","items":{"$ref":"#/components/schemas/Node"}},
    "Odd[Name]":{"type":"object","properties":{"next":{"$ref":"#/components/schemas/Odd[Name]"}}},
    "Tree":{"type":"object","properties":{"kids":{"type":"array","items":{"$ref":"#/components/schemas/Tree"}}}}
  }},
  "paths":{
    "/json":{"post":{"operationId":"putJson","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Json"}}}},
      "responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Node"}}}}}}},
    "/odd":{"get":{"operationId":"getOdd","parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/Node"}}],
      "responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Odd[Name]"}}}}}}},
    "/tree":{"get":{"operationId":"getTree","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"$ref":"#/components/schemas/Tree"}}}}}}}
  }}`

// A component met again inside itself is typed once and then as raw JSON
// (a named struct refers to itself by name), so a recursive document
// generates instead of overflowing the stack. The CLI's walk reads the
// same document without recursing.
func TestOpenAPISDKRecursiveSchemas(t *testing.T) {
	spec, err := oaSDKSpecFor(t, strings.Replace(oaRecursiveDoc, `,"parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/Node"}}]`, "", 1))
	mustNoErr(t, err)
	got := map[string]string{}
	for _, op := range spec.Ops {
		if op.Body != nil {
			got[op.GoName+" body"] = op.Body.goExpr()
		}
		got[op.GoName] = op.ResultType.goExpr()
	}
	want := map[string]string{
		"PutJson body": "map[string]json.RawMessage",
		"PutJson":      "[]json.RawMessage",
		"GetOdd":       "GetOddResponse",
		"GetTree":      "Tree",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %s, want %s", k, got[k], v)
		}
	}
	if fields := spec.Types.structs["GetOddResponse"].Fields; len(fields) != 1 || fields[0].Type.Kind != "raw" {
		t.Errorf("GetOddResponse fields: %+v", fields)
	}
	if fields := spec.Types.structs["Tree"].Fields; len(fields) != 1 || fields[0].Type.goExpr() != "[]Tree" {
		t.Errorf("Tree fields: %+v", fields)
	}
	if _, err := renderOASDKGoFiles(spec); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildOpenAPICLISpec(mustDecodeJSONMap(t, oaRecursiveDoc), CliOptions{Binary: "x", FromOpenAPI: "openapi.json"}, "c"); err == nil || !strings.Contains(err.Error(), "non-scalar schema") {
		t.Fatalf("the CLI over a recursive parameter schema: %v, want the non-scalar refusal", err)
	}
	if _, err := BuildOpenAPICLISpec(mustDecodeJSONMap(t, strings.Replace(oaRecursiveDoc, `,"parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/Node"}}]`, "", 1)), CliOptions{Binary: "x", FromOpenAPI: "openapi.json"}, "c"); err != nil {
		t.Fatalf("the CLI over a recursive document: %v", err)
	}
}

// oaUnionSettings is the union app's settings file, read before a test
// changes directory.
var oaUnionSettings, _ = filepath.Abs(filepath.Join("testdata", "union", "gofastr.settings.yml"))

// With an entity sdk entry and an OpenAPI one (the union app's layout), a
// run takes one entry's settings: --from-openapi or --out picks it, or
// none when it names no entry, and a plain run refuses to guess instead
// of reading the document from one entry and the output directory from
// the other. No run writes into another entry's output directory.
func TestOpenAPISDKEntrySelection(t *testing.T) {
	union, err := os.ReadFile(oaUnionSettings)
	mustNoErr(t, err)
	dir := oaTempModule(t)
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), union, 0o644))
	for _, tc := range []struct {
		name             string
		opts             SdkOptions
		wantOut, wantDoc string
		wantErr          string
	}{
		{name: "plain", wantErr: "lists 2 sdk entries"},
		{name: "from-openapi", opts: SdkOptions{fromOpenAPI: "api/openapi.json"}, wantOut: "gen/apisdk", wantDoc: "api/openapi.json"},
		{name: "out entity", opts: SdkOptions{OutDir: "gen/sdk"}, wantOut: "gen/sdk"},
		{name: "out openapi", opts: SdkOptions{OutDir: "gen/apisdk"}, wantOut: "gen/apisdk", wantDoc: "api/openapi.json"},
		{name: "another document", opts: SdkOptions{fromOpenAPI: "other.json"}, wantErr: "gen/sdk is where the sdk entry for the entity set"},
		{name: "another document elsewhere", opts: SdkOptions{fromOpenAPI: "other.json", OutDir: "gen/other"}, wantOut: "gen/other", wantDoc: "other.json"},
		{name: "another document over an entry", opts: SdkOptions{fromOpenAPI: "other.json", OutDir: "gen/apisdk"}, wantErr: "the OpenAPI document api/openapi.json"},
		{name: "a document over the entity entry", opts: SdkOptions{fromOpenAPI: "api/openapi.json", OutDir: "gen/sdk"}, wantErr: "gen/sdk is where the sdk entry for the entity set"},
		{name: "out unnamed", opts: SdkOptions{OutDir: "gen/x"}, wantOut: "gen/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			opts.set = map[string]bool{}
			err := applySDKConfigDefaults(&opts)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || opts.OutDir != tc.wantOut || opts.fromOpenAPI != tc.wantDoc {
				t.Fatalf("out %q doc %q err %v, want out %q doc %q", opts.OutDir, opts.fromOpenAPI, err, tc.wantOut, tc.wantDoc)
			}
		})
	}
}

// A nullable component keeps its nullability at every use, not only the
// first one that named it.
func TestOpenAPISDKNullableRefPerUse(t *testing.T) {
	doc := oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{"m1":{"$ref":"#/components/schemas/Maybe"},"m2":{"$ref":"#/components/schemas/Maybe"}}}}}}}}}}`,
		`{"schemas":{"Maybe":{"type":["object","null"],"properties":{"x":{"type":"string"}}}}}`)
	spec, err := oaSDKSpecFor(t, doc)
	mustNoErr(t, err)
	for _, f := range spec.Types.structs["AResponse"].Fields {
		if f.Type.Name != "Maybe" || !f.Nullable {
			t.Errorf("%s: %+v nullable %v, want Maybe, nullable", f.Wire, f.Type, f.Nullable)
		}
	}
}

// The OpenAPI document a settings entry names stays inside the project:
// an absolute path or a ../ one is refused, and a symlink out of the
// project fails to read.
func TestOpenAPISDKEntryDocumentStaysInProject(t *testing.T) {
	for _, path := range []string{"../openapi.json", "/etc/openapi.json", "api/../../openapi.json"} {
		_, err := decodeSDKEntry(0, codegen.GeneratorConfig{Name: "sdk", Config: map[string]any{"from_openapi": path}})
		if err == nil || !strings.Contains(err.Error(), "leaves the project") {
			t.Errorf("%s: %v, want the in-project refusal", path, err)
		}
	}
	outside := t.TempDir()
	mustNoErr(t, os.WriteFile(filepath.Join(outside, "openapi.json"), []byte(oaSDKFixture), 0o644))
	dir := oaTempModule(t)
	if err := os.Symlink(filepath.Join(outside, "openapi.json"), filepath.Join(dir, "linked.json")); err != nil {
		t.Skip("no symlinks here")
	}
	_, err := sdkGenerator{}.Generate(t.Context(), &codegen.Context{ProjectDir: dir}, codegen.GeneratorConfig{
		Name: "sdk", Config: map[string]any{"from_openapi": "linked.json"},
	})
	if err == nil || !strings.Contains(err.Error(), "read OpenAPI document") {
		t.Fatalf("a symlink out of the project: %v, want a read error", err)
	}
}

// Two entries for one document are told apart by --out, and no run
// writes into or above another entry's output directory, however the
// directory is spelled.
func TestOpenAPISDKEntryOutputsDoNotOverlap(t *testing.T) {
	dir := oaTempModule(t)
	settings := "codegen:\n  generators:\n    - name: sdk\n    - name: sdk\n      output: a\n      config:\n        from_openapi: api/openapi.json\n    - name: sdk\n      output: b\n      config:\n        from_openapi: api/openapi.json\n        module: example.com/b\n"
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), []byte(settings), 0o644))
	for _, tc := range []struct {
		name, doc, out, wantOut, wantModule, wantErr string
	}{
		{name: "one document, two entries", doc: "api/openapi.json", wantErr: "lists 2 sdk entries"},
		{name: "picked by out", doc: "api/openapi.json", out: "gen/b", wantOut: "gen/b", wantModule: "example.com/b"},
		{name: "inside another entry", doc: "other.json", out: "gen/sdk/go", wantErr: "gen/sdk/go is where the sdk entry for the entity set"},
		{name: "above other entries", doc: "other.json", out: "gen", wantErr: "is where the sdk entry"},
		{name: "absolute spelling", doc: "other.json", out: filepath.Join(dir, "gen", "a"), wantErr: "the OpenAPI document api/openapi.json"},
		{name: "beside them", doc: "other.json", out: "gen/c", wantOut: "gen/c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := SdkOptions{fromOpenAPI: tc.doc, OutDir: tc.out, set: map[string]bool{"from-openapi": true}}
			err := applySDKConfigDefaults(&opts)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || opts.OutDir != tc.wantOut || opts.module != tc.wantModule {
				t.Fatalf("out %q module %q err %v, want %q %q", opts.OutDir, opts.module, err, tc.wantOut, tc.wantModule)
			}
		})
	}
}

// oaChainDoc is a document whose component i is a list of objects naming
// component i+1 twice, so typing each use in place would double the
// types at every step: 2^n structs from n components.
func oaChainDoc(n int) string {
	schemas := map[string]any{}
	for i := 0; i < n; i++ {
		next := map[string]any{"type": "string"}
		if i+1 < n {
			next = map[string]any{"$ref": fmt.Sprintf("#/components/schemas/C%d", i+1)}
		}
		schemas[fmt.Sprintf("C%d", i)] = map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "properties": map[string]any{"a": next, "b": next},
		}}
	}
	doc := map[string]any{
		"openapi":    "3.1.0",
		"components": map[string]any{"schemas": schemas},
		"paths": map[string]any{
			"/a": map[string]any{"get": map[string]any{"operationId": "getA", "responses": map[string]any{"200": map[string]any{
				"description": "ok", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/C0"}}}}}}},
			"/b": map[string]any{"get": map[string]any{"operationId": "getB", "responses": map[string]any{"200": map[string]any{
				"description": "ok", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/C0"}}}}}}},
		},
	}
	raw, _ := json.Marshal(doc)
	return string(raw)
}

// A component typed in place (here a list of inline objects) is typed
// once, its objects named after it, and shared by every use: a fan-out
// chain of 28 components derives 28 types, and two operations returning
// the component share one.
func TestOpenAPISDKInlineComponentTypedOnce(t *testing.T) {
	start := time.Now()
	spec, err := oaSDKSpecFor(t, oaChainDoc(28))
	mustNoErr(t, err)
	if n := len(spec.Types.structs); n != 28 {
		t.Fatalf("the chain derived %d struct types, want 28", n)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("typing the chain took %s", d)
	}
	a, b := spec.Ops[0].ResultType, spec.Ops[1].ResultType
	if a.goExpr() != "[]C0Item" || b.goExpr() != a.goExpr() {
		t.Fatalf("results %s and %s, want one shared []C0Item", a.goExpr(), b.goExpr())
	}
	if _, err := renderOASDKGoFiles(spec); err != nil {
		t.Fatal(err)
	}
}

// A document deriving more struct types than oaMaxStructs is refused
// with an error naming the cap.
func TestOpenAPISDKStructCap(t *testing.T) {
	defer func(n int) { oaMaxStructs = n }(oaMaxStructs)
	oaMaxStructs = 10
	if _, err := oaSDKSpecFor(t, oaChainDoc(9)); err != nil {
		t.Fatalf("9 types under a cap of 10: %v", err)
	}
	_, err := oaSDKSpecFor(t, oaChainDoc(11))
	if err == nil || !strings.Contains(err.Error(), "more than 10 types") {
		t.Fatalf("11 types under a cap of 10: %v, want the cap refusal", err)
	}
}

// {allOf: [{$ref: X}], nullable: true}, the nullable reference
// Swashbuckle and NSwag write, is X and nullable, in both SDKs.
func TestOpenAPISDKSingleAllOfIsTheMember(t *testing.T) {
	doc := oaSDKDoc(`{"/a":{"get":{"operationId":"a","responses":{"200":{"description":"ok","content":{"application/json":{"schema":{"type":"object","properties":{
		"owner":{"allOf":[{"$ref":"#/components/schemas/Person"}],"nullable":true},
		"kind":{"allOf":[{"$ref":"#/components/schemas/Kind"}],"nullable":true},
		"extra":{"allOf":[{"$ref":"#/components/schemas/Person"}],"properties":{"x":{"type":"string"}}}}}}}}}}}}`,
		`{"schemas":{"Person":{"type":"object","properties":{"name":{"type":"string"}}},"Kind":{"type":"string","enum":["a","b"]}}}`)
	spec, err := oaSDKSpecFor(t, doc)
	mustNoErr(t, err)
	got := map[string]string{}
	for _, f := range spec.Types.structs["AResponse"].Fields {
		got[f.Wire] = fmt.Sprintf("%s %s %v", f.Type.goExpr(), f.Type.tsExpr(), f.Nullable)
	}
	for wire, want := range map[string]string{"owner": "Person Person true", "kind": "string string true", "extra": "AResponseExtra AResponseExtra false"} {
		if got[wire] != want {
			t.Errorf("%s: %q, want %q", wire, got[wire], want)
		}
	}
}
