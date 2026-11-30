// Package spellings holds the identity rewrites the 2026-11-02 guard
// bash found keytrim blind to: the same trim spelled strings.Trim /
// TrimLeft / TrimRight / TrimFunc or bytes.TrimSpace, and a request read
// that reaches TrimSpace through a local.
package spellings

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"net/http"
	"net/url"
	"strings"
	"unicode"
)

func trim(id string) string {
	return strings.Trim(id, " ") // want `keytrim: strings\.Trim rewrites the identity value id`
}

func trimRight(tenantKey string) string {
	return strings.TrimRight(tenantKey, " \t\n") // want `keytrim: strings\.TrimRight rewrites the identity value tenantKey`
}

func trimLeft(actorID string) string {
	return strings.TrimLeft(actorID, "\t ") // want `keytrim: strings\.TrimLeft rewrites the identity value actorID`
}

// emptyCutset removes nothing, so it is not the rewrite.
func emptyCutset(id string) string {
	return strings.Trim(id, "")
}

func postFormValue(r *http.Request) string {
	return strings.TrimSpace(r.PostFormValue("tenant_id")) // want `keytrim: strings\.TrimSpace rewrites the identity value r\.PostFormValue\("tenant_id"\)`
}

func trimFunc(userID string) string {
	return strings.TrimFunc(userID, unicode.IsSpace) // want `keytrim: strings\.TrimFunc rewrites the identity value userID`
}

func trimBytes(recordID []byte) []byte {
	return bytes.TrimSpace(recordID) // want `keytrim: bytes\.TrimSpace rewrites the identity value recordID`
}

func throughLocal(vals url.Values) string {
	raw := vals.Get("user_id")
	return strings.TrimSpace(raw) // want `keytrim: strings\.TrimSpace rewrites the identity value raw`
}

// pathValue trims an identity read from the request: a path id or a
// tenant header. Both are reported, since the value is used as a key.
func pathValue(r *http.Request) (string, string) {
	return strings.TrimSpace(r.PathValue("id")), // want `keytrim: strings\.TrimSpace rewrites the identity value r\.PathValue\("id"\)`
		strings.TrimSpace(r.Header.Get("X-Tenant-Id")) // want `keytrim: strings\.TrimSpace rewrites the identity value r\.Header\.Get\("X-Tenant-Id"\)`
}

// lowerHeader names the same header in lower case: Header.Get
// canonicalizes the key, so x-user-id reads X-User-Id.
func lowerHeader(h http.Header) string {
	return strings.TrimSpace(h.Get("x-user-id")) // want `keytrim: strings\.TrimSpace rewrites the identity value h\.Get\("x-user-id"\)`
}

// Silent: a path segment or header that names no identity, and a
// presence check on one that does.
func pathQuiet(r *http.Request) (string, string, bool) {
	return strings.TrimSpace(r.PathValue("slug")), strings.TrimSpace(r.Header.Get("Accept")), strings.TrimSpace(r.PathValue("id")) == ""
}

// Silent: a non-identity operand, a presence check, file contents.
func quiet(name string, b []byte, id string) (string, bool) {
	return strings.Trim(name, " "), strings.Trim(id, " ") == ""
}

func contents(b []byte) string {
	return strings.TrimSpace(string(b))
}

// slugID trims a separator the code put there (appgen
// screenActionComponentID): a non-whitespace cutset is not the rewrite.
func slugID(id string) string {
	return strings.Trim(id, "-")
}

// rawID inspects a JSON-RPC id (core/acp validRequestEnvelope,
// core/moduleproto): whitespace around raw JSON is not the value.
func rawID(frame struct{ ID json.RawMessage }) bool {
	id := bytes.TrimSpace(frame.ID)
	return len(id) > 0 && id[0] == '"'
}

// rawAlias is a host-declared alias of raw JSON: keytrim's rawJSON
// walks the alias chain (since encoding/json v2, json.RawMessage is
// itself an alias of jsontext.Value), so trimming it stays quiet — the
// whitespace around raw JSON is not part of the value.
type rawAlias = json.RawMessage

func rawAliasID(frame struct{ ID rawAlias }) bool {
	id := bytes.TrimSpace(frame.ID)
	return len(id) > 0 && id[0] == '"'
}

// A conversion keeps the value: the identity is still what is trimmed.
func converted(rawID []byte) string {
	return strings.TrimSpace(string(rawID)) // want `keytrim: strings\.TrimSpace rewrites the identity value rawID`
}

// The jsontext spelling of raw JSON is quiet too.
func jsontextID(frame struct{ ID jsontext.Value }) bool {
	id := bytes.TrimSpace(frame.ID)
	return len(id) > 0 && id[0] == '"'
}
