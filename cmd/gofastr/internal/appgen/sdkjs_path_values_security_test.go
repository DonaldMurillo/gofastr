package appgen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

// runClientJS runs script in Node beside client.js, with a client named api
// whose fetch records "METHOD path" in sent.
func runClientJS(t *testing.T, clientJS, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	for name, content := range map[string]string{"client.mjs": clientJS, "probe.mjs": `
import assert from "node:assert/strict";
import { Client } from "./client.mjs";
const sent = [];
const api = new Client({ baseURL: "https://fixture.invalid/api", fetch: async (url, { method }) => {
  sent.push(method + " " + new URL(url).pathname);
  return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
}});
const refused = async (call) => { await assert.rejects(async () => call(), /a path value may not be/, String(call)); };
` + script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), node, "probe.mjs")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
}

// A URL drops a "." segment and reads ".." as the parent, escaped or not, so
// deleting the member ".." deleted the org.
func TestOpenAPIClientJSKeepsItsAddress(t *testing.T) {
	out := oaSDKGenerate(t, oaSDKDoc(`{
		"/orgs/{org}/members/{id}": {"delete": {"operationId": "removeMember",
			"parameters": [{"name": "org", "in": "path", "required": true, "schema": {"type": "string"}},
				{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}],
			"responses": {"200": {"description": "done"}}}},
		"/files/{name}.{ext}/": {"get": {"operationId": "getFile",
			"parameters": [{"name": "name", "in": "path", "required": true, "schema": {"type": "string"}},
				{"name": "ext", "in": "path", "required": true, "schema": {"type": "string"}}],
			"responses": {"200": {"description": "done"}}}}
	}`), "--target=js")
	js, err := os.ReadFile(filepath.Join(out, "js", "client.js"))
	if err != nil {
		t.Fatal(err)
	}
	runClientJS(t, string(js), `
for (const id of ["..", ".", ""]) {
  await refused(() => api.removeMember({ org: "a", id }));
  await refused(() => api.removeMember({ org: id, id: "b" }));
}
await refused(() => api.getFile({ name: "", ext: "" }));
await refused(() => api.getFile({ name: "", ext: "." }));
assert.deepEqual(sent, []);
await api.removeMember({ org: "a", id: "../b" });
await api.removeMember({ org: "...", id: ".b" });
await api.getFile({ name: "a", ext: "" });
assert.deepEqual(sent, ["DELETE /api/orgs/a/members/..%2Fb", "DELETE /api/orgs/.../members/.b", "GET /api/files/a./"]);
`)
}

func TestEntityClientJSKeepsItsAddress(t *testing.T) {
	decls := wireShapeDecls()
	decls[1].Endpoints = []framework.Endpoint{{Name: "seal", SDK: true, Method: "POST", Path: "{id}/seal/{keep_segments}", InputSchema: []schema.Field{
		{Name: "id", Type: schema.String, Required: true}, {Name: "keep_segments", Type: schema.String, Required: true}}}}
	spec, err := buildSDKSpec(decls, &SdkOptions{name: "x", module: "example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	js := ""
	for _, f := range renderSDKJSFiles(spec) {
		if strings.HasSuffix(f.Name, "client.js") {
			js = f.Content
		}
	}
	runClientJS(t, js, `
for (const id of ["..", ".", "", ["a", ".."], ["", "b"], []]) {
  await refused(() => api.accounts.get(id));
  await refused(() => api.accounts.remove(id));
  await refused(() => api.accounts.transition(id, "pay"));
}
await refused(() => api.accounts.transition("a", ".."));
await refused(() => api.accounts.seal("..", "k"));
await refused(() => api.accounts.seal("a", ".."));
assert.deepEqual(sent, []);
await api.accounts.get("a/..");
await api.accounts.get(["a", "b/."]);
await api.tickets.get(7);
await api.accounts.seal("a", "...");
assert.deepEqual(sent, ["GET /api/accounts/a%2F..", "GET /api/accounts/a/b%2F.", "GET /api/tickets/7", "POST /api/accounts/a/seal/..."]);
`)
}
