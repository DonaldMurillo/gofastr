package framework

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/jcs"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Standard Agentic Resource Discovery (ARD v1.0) constants and IANA media types
// (https://agenticresourcediscovery.org/spec/, §3.3, §4.1, §5.1).
const (
	ARDSpecVersion      = "1.0"
	ARDBaseContext      = "https://agenticresourcediscovery.org/context/v1"
	ARDCatalogPath      = "/.well-known/ai-catalog.json"
	ARDManifestPath     = "/.well-known/ard.json"
	ARDCatalogMediaType = "application/ai-catalog+json"

	ARDTypeMCPServerCard    = "application/mcp-server-card+json"
	ARDTypeA2AAgentCard     = "application/a2a-agent-card+json"
	ARDTypeAgentCard        = "application/agent-card+json"
	ARDTypeAgentSkillsJSON  = "application/agent-skills+json"
	ARDTypeAgentSkillsMD    = "application/agent-skills+md"
	ARDTypeAgentSkillsZip   = "application/agent-skills+zip"
	ARDTypeAgentSkillsGzip  = "application/agent-skills+gzip"
	ARDTypeAgentPluginsZip  = "application/agent-plugins+zip"
	ARDTypeAgentPluginsGzip = "application/agent-plugins+gzip"
	ARDTypeAIRegistry       = "application/ai-registry+json"
	ARDTypeAICatalog        = "application/ai-catalog+json"
)

// ARDConfig configures Agentic Resource Discovery (ARD v1.0) publishing at
// /.well-known/ai-catalog.json and /.well-known/ard.json, plus an optional
// ARD Registry REST API (§5.3) when RegistryPath is set.
type ARDConfig struct {
	// SpecVersion is emitted as top-level "specVersion"; empty defaults to "1.0".
	SpecVersion string
	// Publisher is the FQDN used for auto-derived urn:air:<publisher>:<name>
	// identifiers; empty derives it from BaseURL or the request Host (falling
	// back to "agent.localhost" for localhost or IP literals per ARD Appendix C).
	Publisher string
	// Host is the optional manifest operator metadata ("host"). When set,
	// DisplayName is required.
	Host *ARDHost
	// Entries are explicit ARD entries. They take precedence over auto-derived
	// entries sharing the same Identifier or resolved URL.
	Entries []ARDEntry
	// DisableAutoEntries disables automatic entries derived from WithMCP,
	// UIHost's AgentCard, WithAgentSkills, WithAgentPlugin, and RegistryPath.
	DisableAutoEntries bool
	// RegistryPath, when non-empty (for example "/ard"), mounts the ARD §5.3
	// Registry REST API at POST <RegistryPath>/search, POST <RegistryPath>/explore,
	// and GET <RegistryPath>/agents, and advertises an application/ai-registry+json
	// entry in the manifest unless overridden in Entries.
	RegistryPath string
	// Referrals lists upstream ARD registries returned by POST <RegistryPath>/search
	// when a client passes federation: "referrals".
	Referrals []ARDReferral
	// SigningKey, when set, signs each publisher entry's trust manifest
	// (typ "ai-catalog-trust-manifest+jws") and the catalog root
	// (typ "ai-catalog+jws") under AI Catalog's did-web-v1 profile, and
	// publishes the public P-256 JWK at /.well-known/did.json. Requires a
	// pinned AppConfig.BaseURL.
	SigningKey *ARDSigningKey
}

// ARDHost describes the operator of an ARD manifest ("host", ARD §5.1).
type ARDHost struct {
	DisplayName      string `json:"displayName"`
	Identifier       string `json:"identifier,omitempty"`
	DocumentationURL string `json:"documentationUrl,omitempty"`
	LogoURL          string `json:"logoUrl,omitempty"`
}

// ARDEntry describes one discoverable agentic resource (ARD §4).
type ARDEntry struct {
	// Context is an optional JSON-LD @context (string, map[string]any, or slice).
	Context any
	// Identifier is the required absolute URI (conventionally urn:air:<publisher>:<name>[:<kind>]).
	Identifier string
	// DisplayName is the recommended human-readable name (§4.2).
	DisplayName string
	// Type is the required IANA media type (§3.3).
	Type string
	// URL is a reference to the artifact document; mutually exclusive with Data.
	// Root-relative paths are resolved against the app's resolved origin.
	URL string
	// Data embeds the artifact document inline; mutually exclusive with URL.
	Data any
	// RepresentativeQueries are 2–5 natural-language search examples (§4.2).
	RepresentativeQueries []string
	// Capabilities are short skill or tool tokens for structured filtering.
	Capabilities []string
	// Description is a short natural-language summary of the resource.
	Description string
	// Tags are keywords for filtering and faceting.
	Tags []string
	// Version is the artifact release version (§4.6).
	Version string
	// UpdatedAt is an RFC 3339 date-time with a UTC offset (§4.6).
	UpdatedAt string
	// Digest is the cryptographic digest of the described artifact.
	Digest string
	// Metadata holds custom scalar key-value pairs (string, number, bool, or nil).
	Metadata map[string]any
	// Publisher identifies the entity responsible for the artifact.
	Publisher *ARDPublisher
	// TrustManifests carries contributor-attributed identity, provenance, and
	// compliance attestations (§4.5).
	TrustManifests []ARDTrustManifest
	// Extensions carries extra JSON-LD namespaced terms merged into the entry
	// object (for example "okf:taxonomy"). Keys must not collide with core terms.
	Extensions map[string]any
}

// ARDPublisher identifies the organization responsible for an ARD entry.
type ARDPublisher struct {
	Identifier   string `json:"identifier"`
	DisplayName  string `json:"displayName"`
	IdentityType string `json:"identityType,omitempty"`
}

// ARDTrustManifest groups one contributor's identity, compliance, and provenance
// claims about an artifact (ARD §4.5).
type ARDTrustManifest struct {
	Contributor          string           `json:"contributor"`
	Subject              *ARDTrustSubject `json:"subject,omitempty"`
	Signature            *ARDSignature    `json:"signature,omitempty"`
	AdditionalSignatures any              `json:"additionalSignatures,omitempty"`
	TrustSchema          *ARDTrustSchema  `json:"trustSchema,omitempty"`
	Attestations         []ARDAttestation `json:"attestations,omitempty"`
	Provenance           []ARDProvenance  `json:"provenance,omitempty"`
	Extensions           map[string]any   `json:"extensions,omitempty"`
}

// ARDTrustSubject binds trust manifest claims to an artifact digest and/or URL.
type ARDTrustSubject struct {
	Identifier       string            `json:"identifier"`
	Type             string            `json:"type"`
	Digest           string            `json:"digest,omitempty"`
	URL              string            `json:"url,omitempty"`
	Version          string            `json:"version,omitempty"`
	ExtensionDigests map[string]string `json:"extensionDigests,omitempty"`
}

// ARDSignature is a detached JWS signature over a trust manifest (§4.5.1).
type ARDSignature struct {
	Signer    string `json:"signer"`
	Profile   string `json:"profile"`
	IssuedAt  string `json:"issuedAt"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	JWS       string `json:"jws"`
}

// ARDTrustSchema names the trust framework governing verification (§4.5.2).
type ARDTrustSchema struct {
	Identifier          string   `json:"identifier"`
	Version             string   `json:"version"`
	GovernanceURI       string   `json:"governanceUri,omitempty"`
	VerificationMethods []string `json:"verificationMethods,omitempty"`
}

// ARDAttestation references a verifiable compliance, scan, or provenance claim.
type ARDAttestation struct {
	Type        string `json:"type"`
	URI         string `json:"uri"`
	Digest      string `json:"digest,omitempty"`
	Size        *int64 `json:"size,omitempty"`
	Description string `json:"description,omitempty"`
}

// ARDProvenance records one lineage step for an artifact.
type ARDProvenance struct {
	Relation     string `json:"relation"`
	SourceID     string `json:"sourceId"`
	SourceDigest string `json:"sourceDigest,omitempty"`
	RegistryURI  string `json:"registryUri,omitempty"`
	StatementURI string `json:"statementUri,omitempty"`
	SignatureRef string `json:"signatureRef,omitempty"`
}

// ARDReferral names an upstream ARD registry returned in referrals federation mode.
type ARDReferral struct {
	Identifier  string `json:"identifier"`
	DisplayName string `json:"displayName"`
	Type        string `json:"type"`
	URL         string `json:"url"`
}

var ardReservedEntryKeys = map[string]bool{
	"@context":              true,
	"identifier":            true,
	"displayName":           true,
	"type":                  true,
	"url":                   true,
	"data":                  true,
	"representativeQueries": true,
	"capabilities":          true,
	"description":           true,
	"tags":                  true,
	"version":               true,
	"updatedAt":             true,
	"digest":                true,
	"metadata":              true,
	"publisher":             true,
	"trustManifests":        true,
	"score":                 true,
	"source":                true,
}

// WithARD serves the Agentic Resource Discovery (ARD v1.0) manifest at both
// /.well-known/ai-catalog.json and /.well-known/ard.json with identical bytes.
// When cfg.RegistryPath is set, it also mounts the ARD Registry REST API
// (POST /search, POST /explore, GET /agents). When cfg.SigningKey is set, it
// signs publisher trust manifests and the catalog root under AI Catalog's
// did-web-v1 profile and publishes /.well-known/did.json (requires BaseURL).
// Invalid configurations panic at option construction time.
func WithARD(cfg ARDConfig) AppOption {
	cloned := cloneARDConfig(cfg)
	validateARDConfig(&cloned)
	signer, err := resolveARDSigningKey(cloned.SigningKey)
	if err != nil {
		panic("framework.WithARD: " + err.Error())
	}
	return func(a *App) {
		a.ard = &cloned
		a.ardSigner = signer
	}
}

func cloneARDConfig(cfg ARDConfig) ARDConfig {
	out := cfg
	out.SpecVersion = strings.TrimSpace(cfg.SpecVersion)
	out.Publisher = strings.ToLower(strings.TrimSpace(cfg.Publisher))
	rawRegistryPath := strings.TrimSpace(cfg.RegistryPath)
	if rawRegistryPath == "/" {
		panic("framework.WithARD: RegistryPath must be a non-root prefix (e.g. \"/ard\")")
	}
	out.RegistryPath = strings.TrimRight(rawRegistryPath, "/")
	if cfg.Host != nil {
		h := *cfg.Host
		out.Host = &h
	}
	if cfg.SigningKey != nil {
		sk := *cfg.SigningKey
		out.SigningKey = &sk
	}
	if cfg.Entries != nil {
		out.Entries = make([]ARDEntry, len(cfg.Entries))
		for i, e := range cfg.Entries {
			out.Entries[i] = cloneARDEntry(e)
		}
	}
	if cfg.Referrals != nil {
		out.Referrals = slices.Clone(cfg.Referrals)
	}
	return out
}

func cloneARDEntry(e ARDEntry) ARDEntry {
	out := e
	out.Context = deepCloneJSONValue(e.Context)
	out.Data = deepCloneJSONValue(e.Data)
	out.RepresentativeQueries = slices.Clone(e.RepresentativeQueries)
	out.Capabilities = slices.Clone(e.Capabilities)
	out.Tags = slices.Clone(e.Tags)
	if e.Metadata != nil {
		out.Metadata = maps.Clone(e.Metadata)
	}
	if e.Publisher != nil {
		p := *e.Publisher
		out.Publisher = &p
	}
	if e.TrustManifests != nil {
		out.TrustManifests = make([]ARDTrustManifest, len(e.TrustManifests))
		for i, tm := range e.TrustManifests {
			out.TrustManifests[i] = cloneARDTrustManifest(tm)
		}
	}
	if e.Extensions != nil {
		out.Extensions = deepCloneJSONMap(e.Extensions)
	}
	return out
}

func cloneARDTrustManifest(tm ARDTrustManifest) ARDTrustManifest {
	c := tm
	if tm.Subject != nil {
		s := *tm.Subject
		s.ExtensionDigests = maps.Clone(tm.Subject.ExtensionDigests)
		c.Subject = &s
	}
	if tm.Signature != nil {
		sig := *tm.Signature
		c.Signature = &sig
	}
	c.AdditionalSignatures = deepCloneJSONValue(tm.AdditionalSignatures)
	if tm.TrustSchema != nil {
		ts := *tm.TrustSchema
		ts.VerificationMethods = slices.Clone(tm.TrustSchema.VerificationMethods)
		c.TrustSchema = &ts
	}
	if tm.Attestations != nil {
		c.Attestations = cloneARDAttestations(tm.Attestations)
	}
	c.Provenance = slices.Clone(tm.Provenance)
	if tm.Extensions != nil {
		c.Extensions = deepCloneJSONMap(tm.Extensions)
	}
	return c
}

func cloneARDAttestations(in []ARDAttestation) []ARDAttestation {
	out := make([]ARDAttestation, len(in))
	for i, att := range in {
		ac := att
		if att.Size != nil {
			sz := *att.Size
			ac.Size = &sz
		}
		out[i] = ac
	}
	return out
}

type cloneVisitKey struct {
	ptr    uintptr
	kind   reflect.Kind
	length int
}

func deepCloneJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	return deepCloneJSONMapSeen(in, map[cloneVisitKey]bool{})
}

func enterCloneCycle(key cloneVisitKey, seen map[cloneVisitKey]bool) func() {
	if key.ptr == 0 {
		return func() {}
	}
	if seen[key] {
		panic("framework.WithARD: cyclic value is not valid JSON")
	}
	seen[key] = true
	return func() { delete(seen, key) }
}

func deepCloneJSONMapSeen(in map[string]any, seen map[cloneVisitKey]bool) map[string]any {
	if in == nil {
		return nil
	}
	defer enterCloneCycle(cloneVisitKey{ptr: reflect.ValueOf(in).Pointer(), kind: reflect.Map}, seen)()
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = deepCloneJSONValueSeen(v, seen)
	}
	return out
}

func deepCloneJSONValue(v any) any {
	return deepCloneJSONValueSeen(v, map[cloneVisitKey]bool{})
}

func deepCloneJSONValueSeen(v any, seen map[cloneVisitKey]bool) any {
	if v == nil {
		return nil
	}
	if out, ok := cloneKnownJSONValue(v, seen); ok {
		return out
	}
	if hasJSONEncoder(v) {
		return detachStructJSON(v)
	}
	return cloneReflectJSONValue(v, seen)
}

func hasJSONEncoder(v any) bool {
	switch v.(type) {
	case json.Marshaler, encoding.TextMarshaler:
		return true
	}
	return false
}

// cloneJSONElem clones an element the way encoding/json reads it: one it can
// address is encoded through its pointer, so pointer-receiver encoders count.
func cloneJSONElem(rv reflect.Value, seen map[cloneVisitKey]bool) any {
	if k := rv.Kind(); rv.CanAddr() && k != reflect.Pointer && k != reflect.Interface {
		if p := rv.Addr().Interface(); k == reflect.Struct || hasJSONEncoder(p) {
			return detachStructJSON(p)
		}
		if k == reflect.Array {
			return cloneReflectArraySeen(rv, seen)
		}
	}
	return deepCloneJSONValueSeen(rv.Interface(), seen)
}

func cloneKnownJSONValue(v any, seen map[cloneVisitKey]bool) (any, bool) {
	switch x := v.(type) {
	case json.RawMessage:
		if x == nil {
			return nil, true
		}
		return append(json.RawMessage(nil), x...), true
	case []byte:
		if x == nil {
			return nil, true
		}
		return bytes.Clone(x), true
	case map[string]any:
		return deepCloneJSONMapSeen(x, seen), true
	case map[string]string:
		return maps.Clone(x), true
	case []any:
		return cloneAnySliceSeen(x, seen), true
	case []string:
		return slices.Clone(x), true
	case time.Time:
		return x, true
	default:
		return nil, false
	}
}

func cloneAnySliceSeen(x []any, seen map[cloneVisitKey]bool) any {
	if x == nil {
		return nil
	}
	if len(x) > 0 {
		defer enterCloneCycle(cloneVisitKey{ptr: reflect.ValueOf(x).Pointer(), kind: reflect.Slice, length: len(x)}, seen)()
	}
	out := make([]any, len(x))
	for i, elem := range x {
		out[i] = deepCloneJSONValueSeen(elem, seen)
	}
	return out
}

func cloneReflectJSONValue(v any, seen map[cloneVisitKey]bool) any {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		return cloneReflectMapSeen(rv, v, seen)
	case reflect.Slice:
		return cloneReflectSliceSeen(rv, v, seen)
	case reflect.Array:
		return cloneReflectArraySeen(rv, seen)
	case reflect.Pointer:
		return cloneReflectPointerSeen(rv, v, seen)
	case reflect.Struct:
		return detachStructJSON(v)
	default:
		return v
	}
}

func cloneReflectArraySeen(rv reflect.Value, seen map[cloneVisitKey]bool) any {
	out := make([]any, rv.Len())
	for i := range rv.Len() {
		out[i] = cloneJSONElem(rv.Index(i), seen)
	}
	return out
}

func cloneReflectMapSeen(rv reflect.Value, orig any, seen map[cloneVisitKey]bool) any {
	if rv.IsNil() || rv.Type().Key().Kind() != reflect.String {
		return orig
	}
	defer enterCloneCycle(cloneVisitKey{ptr: rv.Pointer(), kind: reflect.Map}, seen)()
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		out[iter.Key().String()] = deepCloneJSONValueSeen(iter.Value().Interface(), seen)
	}
	return out
}

func cloneReflectSliceSeen(rv reflect.Value, orig any, seen map[cloneVisitKey]bool) any {
	if rv.IsNil() {
		return orig
	}
	if elem := rv.Type().Elem(); elem.Kind() == reflect.Uint8 && !hasJSONEncoder(reflect.New(elem).Interface()) {
		return bytes.Clone(rv.Bytes())
	}
	if rv.Len() > 0 {
		defer enterCloneCycle(cloneVisitKey{ptr: rv.Pointer(), kind: reflect.Slice, length: rv.Len()}, seen)()
	}
	out := make([]any, rv.Len())
	for i := range rv.Len() {
		out[i] = cloneJSONElem(rv.Index(i), seen)
	}
	return out
}

func cloneReflectPointerSeen(rv reflect.Value, orig any, seen map[cloneVisitKey]bool) any {
	if rv.IsNil() {
		return nil
	}
	defer enterCloneCycle(cloneVisitKey{ptr: rv.Pointer(), kind: reflect.Pointer}, seen)()
	switch rv.Elem().Kind() {
	case reflect.Struct:
		return detachStructJSON(orig)
	case reflect.Array:
		return cloneReflectArraySeen(rv.Elem(), seen)
	}
	return deepCloneJSONValueSeen(rv.Elem().Interface(), seen)
}

func detachStructJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var detached any
	if err := jsonexact.Unmarshal(b, &detached); err != nil {
		return v
	}
	return detached
}

func validateARDConfig(cfg *ARDConfig) {
	if cfg.Publisher != "" && (!isStrictDNSName(cfg.Publisher) || cfg.Publisher == "localhost") {
		panic("framework.WithARD: Publisher must be a valid DNS domain name")
	}
	validateARDHost(cfg.Host)
	validateWellKnownRoutePath("framework.WithARD", "RegistryPath", cfg.RegistryPath)
	validateARDReferrals(cfg.Referrals)
	validateARDEntriesUniqueness(cfg.Entries)
}

func validateARDHost(h *ARDHost) {
	if h == nil {
		return
	}
	if strings.TrimSpace(h.DisplayName) == "" {
		panic("framework.WithARD: Host.DisplayName is required when Host is set")
	}
	if !utf8.ValidString(h.DisplayName) {
		panic("framework.WithARD: Host.DisplayName must be valid UTF-8")
	}
	validateWellKnownURL("framework.WithARD", "Host.DocumentationURL", h.DocumentationURL)
	validateWellKnownURL("framework.WithARD", "Host.LogoURL", h.LogoURL)
}

func validateARDReferrals(refs []ARDReferral) {
	for i := range refs {
		r := &refs[i]
		if !isValidAbsoluteURI(r.Identifier) {
			panic(fmt.Sprintf("framework.WithARD: Referrals[%d].Identifier must be a valid absolute URI", i))
		}
		if strings.TrimSpace(r.DisplayName) == "" {
			panic(fmt.Sprintf("framework.WithARD: Referrals[%d].DisplayName is required", i))
		}
		if r.Type == "" {
			r.Type = ARDTypeAIRegistry
		}
		if r.Type != ARDTypeAIRegistry && r.Type != "application/ai-registry" {
			panic(fmt.Sprintf("framework.WithARD: Referrals[%d].Type must be application/ai-registry+json or application/ai-registry", i))
		}
		if strings.TrimSpace(r.URL) == "" {
			panic(fmt.Sprintf("framework.WithARD: Referrals[%d].URL is required", i))
		}
		validateWellKnownURL("framework.WithARD", fmt.Sprintf("Referrals[%d].URL", i), r.URL)
	}
}

type ardEntryIDState struct {
	unversioned bool
	versions    map[string]bool
}

func validateARDEntriesUniqueness(entries []ARDEntry) {
	seen := make(map[string]*ardEntryIDState, len(entries))
	for i, e := range entries {
		validateARDEntry(i, e)
		st := seen[e.Identifier]
		if st == nil {
			st = &ardEntryIDState{versions: map[string]bool{}}
			seen[e.Identifier] = st
		}
		recordARDEntryVersion(i, e, st)
	}
}

func recordARDEntryVersion(i int, e ARDEntry, st *ardEntryIDState) {
	if e.Version == "" {
		if st.unversioned || len(st.versions) > 0 {
			panic(fmt.Sprintf("framework.WithARD: Entries[%d] (%s): an entry without Version must be the only entry with its Identifier", i, e.Identifier))
		}
		st.unversioned = true
		return
	}
	if st.unversioned || st.versions[e.Version] {
		panic(fmt.Sprintf("framework.WithARD: Entries[%d] (%s): duplicate (Identifier, Version) pair (%q)", i, e.Identifier, e.Version))
	}
	st.versions[e.Version] = true
}

func validateUTF8Slice(prefix string, ss []string) {
	for _, s := range ss {
		if !utf8.ValidString(s) {
			panic(prefix + ": invalid UTF-8")
		}
	}
}

func validateARDEntry(idx int, e ARDEntry) {
	prefix := fmt.Sprintf("framework.WithARD: Entries[%d]", idx)
	validateARDEntryBasics(prefix, e)
	validateARDEntryMetadata(prefix, e)
	for j, tm := range e.TrustManifests {
		validateARDTrustManifest(fmt.Sprintf("%s.TrustManifests[%d]", prefix, j), e, tm)
	}
	for _, k := range slices.Sorted(maps.Keys(e.Extensions)) {
		if ardReservedEntryKeys[k] {
			panic(fmt.Sprintf("%s.Extensions[%q]: collides with core ARD entry term", prefix, k))
		}
		validateJCSValue(fmt.Sprintf("%s.Extensions[%q]", prefix, k), e.Extensions[k])
	}
}

func validateARDEntryBasics(prefix string, e ARDEntry) {
	if !isValidAbsoluteURI(e.Identifier) {
		panic(prefix + ": Identifier must be a valid absolute URI")
	}
	if !utf8.ValidString(e.Identifier) || !utf8.ValidString(e.DisplayName) || !utf8.ValidString(e.Description) {
		panic(prefix + ": Identifier, DisplayName, and Description must be valid UTF-8")
	}
	validateUTF8Slice(prefix+".Capabilities", e.Capabilities)
	validateUTF8Slice(prefix+".Tags", e.Tags)
	validateUTF8Slice(prefix+".RepresentativeQueries", e.RepresentativeQueries)
	if strings.TrimSpace(e.Type) == "" {
		panic(prefix + ": Type is required")
	}
	if (e.URL != "") == (e.Data != nil) {
		panic(prefix + ": exactly one of URL or Data must be set")
	}
	if e.URL != "" {
		validateWellKnownURL("framework.WithARD", prefix+".URL", e.URL)
	} else {
		validateJCSValue(prefix+".Data", e.Data)
	}
}

func validateARDEntryMetadata(prefix string, e ARDEntry) {
	if e.Context != nil {
		validateJCSValue(prefix+".Context", e.Context)
	}
	if e.UpdatedAt != "" {
		if _, err := parseARDRFC3339(e.UpdatedAt); err != nil {
			panic(prefix + ": UpdatedAt must be RFC 3339 with a UTC offset")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(e.Metadata)) {
		if !utf8.ValidString(k) || !isValidARDMetadataScalar(e.Metadata[k]) {
			panic(fmt.Sprintf("%s.Metadata[%q]: value must be valid UTF-8 string, JCS-safe finite number, bool, or nil", prefix, k))
		}
	}
	if e.Publisher != nil && (strings.TrimSpace(e.Publisher.Identifier) == "" || strings.TrimSpace(e.Publisher.DisplayName) == "") {
		panic(prefix + ".Publisher: Identifier and DisplayName are required")
	}
}

func validateARDTrustManifest(tp string, e ARDEntry, tm ARDTrustManifest) {
	if !isValidAbsoluteURI(tm.Contributor) {
		panic(tp + ": Contributor must be an absolute URI")
	}
	validateARDTrustSubject(tp, e, tm.Subject)
	validateARDTrustSignature(tp, tm)
	if tm.AdditionalSignatures != nil {
		validateJCSValue(tp+".AdditionalSignatures", tm.AdditionalSignatures)
	}
	if tm.TrustSchema != nil && (strings.TrimSpace(tm.TrustSchema.Identifier) == "" || strings.TrimSpace(tm.TrustSchema.Version) == "") {
		panic(tp + ".TrustSchema: Identifier and Version are required")
	}
	validateARDTrustEvidence(tp, tm)
}

func validateARDTrustSubject(tp string, e ARDEntry, subj *ARDTrustSubject) {
	if subj == nil {
		return
	}
	if strings.TrimSpace(subj.Identifier) == "" || strings.TrimSpace(subj.Type) == "" {
		panic(tp + ".Subject: Identifier and Type are required")
	}
	if subj.Identifier != e.Identifier || subj.Type != e.Type {
		panic(tp + ".Subject: Identifier and Type must match the parent entry")
	}
	if subj.Digest == "" && subj.URL == "" {
		panic(tp + ".Subject: at least one of Digest or URL is required")
	}
	if subj.URL != "" {
		validateWellKnownURL("framework.WithARD", tp+".Subject.URL", subj.URL)
	}
	if subj.Version != "" && subj.Version != e.Version {
		panic(tp + ".Subject.Version: must equal entry Version when set")
	}
}

func validateARDTrustSignature(tp string, tm ARDTrustManifest) {
	if tm.Signature == nil {
		return
	}
	if tm.Subject == nil {
		panic(tp + ": Signature requires Subject")
	}
	if tm.Signature.Signer != tm.Contributor {
		panic(tp + ".Signature.Signer: must equal Contributor")
	}
	if strings.TrimSpace(tm.Signature.Profile) == "" || strings.TrimSpace(tm.Signature.IssuedAt) == "" || strings.TrimSpace(tm.Signature.JWS) == "" {
		panic(tp + ".Signature: Profile, IssuedAt, and JWS are required")
	}
	if _, err := parseARDRFC3339(tm.Signature.IssuedAt); err != nil {
		panic(tp + ".Signature.IssuedAt: must be RFC 3339 with a UTC offset")
	}
	if tm.Signature.ExpiresAt != "" {
		if _, err := parseARDRFC3339(tm.Signature.ExpiresAt); err != nil {
			panic(tp + ".Signature.ExpiresAt: must be RFC 3339 with a UTC offset")
		}
	}
}

func validateARDTrustEvidence(tp string, tm ARDTrustManifest) {
	for k, att := range tm.Attestations {
		if strings.TrimSpace(att.Type) == "" || !isValidAbsoluteURI(att.URI) {
			panic(fmt.Sprintf("%s.Attestations[%d]: Type and absolute URI are required", tp, k))
		}
		if att.Size != nil && *att.Size < 0 {
			panic(fmt.Sprintf("%s.Attestations[%d]: Size must be non-negative", tp, k))
		}
	}
	for k, prov := range tm.Provenance {
		if strings.TrimSpace(prov.Relation) == "" || strings.TrimSpace(prov.SourceID) == "" {
			panic(fmt.Sprintf("%s.Provenance[%d]: Relation and SourceID are required", tp, k))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(tm.Extensions)) {
		validateJCSValue(fmt.Sprintf("%s.Extensions[%q]", tp, k), tm.Extensions[k])
	}
}

const maxSafeJCSInt64 = (1 << 53) - 1

func isValidJCSNumber(n json.Number) bool {
	s := string(n)
	if s == "" {
		return false
	}
	if _, err := jcs.Canonicalize(n); err != nil {
		return false
	}
	if !strings.ContainsAny(s, ".eE") {
		iv, err := strconv.ParseInt(s, 10, 64)
		return err == nil && iv >= -maxSafeJCSInt64 && iv <= maxSafeJCSInt64
	}
	fv, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0)
}

func isValidARDMetadataScalar(v any) bool {
	switch x := v.(type) {
	case nil, bool, int8, int16, int32, uint8, uint16, uint32:
		return true
	case string:
		return utf8.ValidString(x)
	case int:
		return int64(x) >= -maxSafeJCSInt64 && int64(x) <= maxSafeJCSInt64
	case int64:
		return x >= -maxSafeJCSInt64 && x <= maxSafeJCSInt64
	case uint:
		return uint64(x) <= maxSafeJCSInt64
	case uint64:
		return x <= maxSafeJCSInt64
	case json.Number:
		return isValidJCSNumber(x)
	case float32:
		return !math.IsNaN(float64(x)) && !math.IsInf(float64(x), 0)
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	default:
		return false
	}
}

func validateJCSValue(field string, v any) {
	if v == nil {
		return
	}
	if validateJCSScalar(field, v) || validateJCSCollection(field, v) {
		return
	}
	validateJCSReflect(field, v)
	if _, err := jcs.Canonicalize(v); err != nil {
		panic(fmt.Sprintf("%s: value is not JCS-canonicalizable: %v", field, err))
	}
}

func validateJCSScalar(field string, v any) bool {
	switch x := v.(type) {
	case bool, int8, int16, int32, uint8, uint16, uint32, []byte:
		return true
	case string:
		if !utf8.ValidString(x) {
			panic(field + ": contains invalid UTF-8")
		}
		return true
	case float32:
		validateJCSFloat(field, float64(x))
		return true
	case float64:
		validateJCSFloat(field, x)
		return true
	case int:
		validateJCSInt(field, int64(x))
		return true
	case int64:
		validateJCSInt(field, x)
		return true
	case uint:
		validateJCSUint(field, uint64(x))
		return true
	case uint64:
		validateJCSUint(field, x)
		return true
	case json.Number:
		if !isValidJCSNumber(x) {
			panic(field + ": json.Number is invalid or outside I-JSON safe integer range")
		}
		return true
	default:
		return false
	}
}

func validateJCSFloat(field string, f float64) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		panic(field + ": contains non-finite float")
	}
}

func validateJCSInt(field string, n int64) {
	if n < -maxSafeJCSInt64 || n > maxSafeJCSInt64 {
		panic(field + ": integer exceeds IEEE 754 / I-JSON safe range (±(2^53-1))")
	}
}

func validateJCSUint(field string, n uint64) {
	if n > maxSafeJCSInt64 {
		panic(field + ": integer exceeds IEEE 754 / I-JSON safe range (2^53-1)")
	}
}

func validateJCSCollection(field string, v any) bool {
	switch x := v.(type) {
	case json.RawMessage:
		validateJCSRawJSON(field, x)
		return true
	case map[string]any:
		validateJCSAnyMap(field, x)
		return true
	case map[string]string:
		validateJCSStringMap(field, x)
		return true
	case []any:
		for i, elem := range x {
			validateJCSValue(fmt.Sprintf("%s[%d]", field, i), elem)
		}
		return true
	case []string:
		validateUTF8Slice(field, x)
		return true
	default:
		return false
	}
}

func validateJCSRawJSON(field string, raw json.RawMessage) {
	if _, err := jcs.CanonicalizeJSON(raw); err != nil {
		panic(fmt.Sprintf("%s: raw JSON is not JCS-canonicalizable: %v", field, err))
	}
	var decoded any
	if err := jsonexact.Unmarshal(raw, &decoded); err != nil {
		panic(fmt.Sprintf("%s: invalid raw JSON: %v", field, err))
	}
	validateJCSValue(field, decoded)
}

func validateJCSAnyMap(field string, m map[string]any) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !utf8.ValidString(k) {
			panic(field + ": map key contains invalid UTF-8")
		}
		validateJCSValue(field+"."+k, m[k])
	}
}

func validateJCSStringMap(field string, m map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !utf8.ValidString(k) || !utf8.ValidString(m[k]) {
			panic(field + ": map contains invalid UTF-8")
		}
	}
}

func validateJCSReflect(field string, v any) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Func, reflect.Chan, reflect.Complex64, reflect.Complex128, reflect.UnsafePointer:
		panic(fmt.Sprintf("%s: unsupported non-JSON type %T", field, v))
	case reflect.Pointer:
		if !rv.IsNil() {
			validateJCSValue(field, rv.Elem().Interface())
		}
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			validateJCSValue(fmt.Sprintf("%s[%d]", field, i), rv.Index(i).Interface())
		}
	case reflect.Map:
		validateJCSReflectMap(field, rv)
	}
}

func validateJCSReflectMap(field string, rv reflect.Value) {
	if rv.Type().Key().Kind() != reflect.String {
		panic(fmt.Sprintf("%s: JSON map keys must be strings", field))
	}
	iter := rv.MapRange()
	for iter.Next() {
		k := iter.Key().String()
		if !utf8.ValidString(k) {
			panic(field + ": map key contains invalid UTF-8")
		}
		validateJCSValue(field+"."+k, iter.Value().Interface())
	}
}

type ardSignedCache struct {
	mu        sync.Mutex
	refreshMu sync.Mutex
	base      string
	hash      [32]byte
	body      []byte
	entries   []ARDEntry
	expires   time.Time
}

func validatePinnedSigningBaseURL(raw string) string {
	base := strings.TrimRight(raw, "/")
	if base == "" {
		panic("framework.WithARD: SigningKey requires an explicit AppConfig.BaseURL so signed catalog URLs cannot be derived from a request Host header")
	}
	for i := 0; i < len(base); i++ {
		if base[i] <= ' ' || base[i] == 0x7f {
			panic("framework.WithARD: AppConfig.BaseURL contains whitespace or control bytes")
		}
	}
	u, err := url.Parse(base)
	if err != nil || !(strings.EqualFold(u.Scheme, "https") || strings.EqualFold(u.Scheme, "http")) || u.Host == "" || u.Hostname() == "" {
		panic("framework.WithARD: AppConfig.BaseURL must be a valid http(s) URL when SigningKey is set")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		panic("framework.WithARD: AppConfig.BaseURL must be an origin without path, userinfo, query, or fragment when SigningKey is set")
	}
	if strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname()) {
		panic("framework.WithARD: AppConfig.BaseURL must use https for non-loopback hosts when SigningKey is set")
	}
	return base
}

func handleDiscoveryCORSPreflight(methods string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", methods)
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *App) mountARD() {
	if a.ard == nil || a.ardMounted {
		return
	}
	if a.ardSigner != nil {
		base := validatePinnedSigningBaseURL(a.Config.BaseURL)
		a.validateDIDWebARDConsistency(base)
		wantDID := "did:web:" + a.didWebDomain(base)
		if a.ard.Host != nil && a.ard.Host.Identifier != "" && a.ard.Host.Identifier != wantDID {
			panic(fmt.Sprintf("framework.WithARD: Host.Identifier %q must match signer DID %q when SigningKey is set", a.ard.Host.Identifier, wantDID))
		}
		a.mountDIDWeb()
	}
	if len(a.ard.Referrals) > 0 && a.ard.RegistryPath == "" {
		slog.Warn("framework.WithARD: Referrals configured without RegistryPath; referrals are only served by the ARD Registry /search endpoint")
	}
	a.ardMounted = true
	a.router.Get(ARDCatalogPath, http.HandlerFunc(a.handleARDManifest))
	a.router.Get(ARDManifestPath, http.HandlerFunc(a.handleARDManifest))
	if rp := a.ard.RegistryPath; rp != "" {
		a.router.Post(rp+"/search", http.HandlerFunc(a.handleARDSearch))
		a.router.Handle(http.MethodOptions, rp+"/search", handleDiscoveryCORSPreflight("POST, OPTIONS"))
		a.router.Post(rp+"/explore", http.HandlerFunc(a.handleARDExplore))
		a.router.Handle(http.MethodOptions, rp+"/explore", handleDiscoveryCORSPreflight("POST, OPTIONS"))
		a.router.Get(rp+"/agents", http.HandlerFunc(a.handleARDAgents))
		a.router.Handle(http.MethodOptions, rp+"/agents", handleDiscoveryCORSPreflight("GET, OPTIONS"))
	}
	for _, mountable := range a.mountables {
		if discovery, ok := mountable.(interface{ SetARDManifestPaths(string, string) }); ok {
			discovery.SetARDManifestPaths(ARDCatalogPath, ARDManifestPath)
		}
	}
}

func (a *App) handleARDManifest(w http.ResponseWriter, r *http.Request) {
	if a.ard == nil {
		http.NotFound(w, r)
		return
	}
	if a.ardSigner != nil {
		body, _, err := a.signedARDSnapshot(strings.TrimRight(a.Config.BaseURL, "/"))
		if err != nil {
			i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
			return
		}
		w.Header().Set("Content-Type", ARDCatalogMediaType+"; charset=utf-8")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(body)
		return
	}
	base := a.resolveWellKnownBase(r)
	doc := a.buildARDManifest(base)
	w.Header().Set("Content-Type", ARDCatalogMediaType+"; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	a.writeWellKnownJSON(w, r, doc)
}

func (a *App) signedARDSnapshot(base string) ([]byte, []ARDEntry, error) {
	unsigned := a.resolvedARDEntries(base)
	renderedUnsigned := make([]map[string]any, 0, len(unsigned))
	for _, e := range unsigned {
		renderedUnsigned = append(renderedUnsigned, renderARDEntry(e, true))
	}
	canonical, err := jcs.Canonicalize(a.ardManifestEnvelope(base, renderedUnsigned))
	if err != nil {
		slog.Error("ard: canonicalizing manifest failed", "error", err)
		return nil, nil, err
	}
	sum := sha256.Sum256(canonical)
	now := time.Now().UTC().Truncate(time.Second)

	a.ardSigned.mu.Lock()
	if a.ardSigned.base == base && a.ardSigned.hash == sum && len(a.ardSigned.body) > 0 &&
		(a.ardSigned.expires.IsZero() || now.Before(a.ardSigned.expires)) {
		body := a.ardSigned.body
		entries := a.ardSigned.entries
		a.ardSigned.mu.Unlock()
		return body, entries, nil
	}
	a.ardSigned.mu.Unlock()

	a.ardSigned.refreshMu.Lock()
	defer a.ardSigned.refreshMu.Unlock()

	now = time.Now().UTC().Truncate(time.Second)
	a.ardSigned.mu.Lock()
	if a.ardSigned.base == base && a.ardSigned.hash == sum && len(a.ardSigned.body) > 0 &&
		(a.ardSigned.expires.IsZero() || now.Before(a.ardSigned.expires)) {
		body := a.ardSigned.body
		entries := a.ardSigned.entries
		a.ardSigned.mu.Unlock()
		return body, entries, nil
	}
	a.ardSigned.mu.Unlock()

	doc, signedEntries, err := a.buildSignedARDManifest(base, unsigned, now, true)
	if err != nil {
		slog.Error("ard: signing catalog manifest failed", "error", err)
		return nil, nil, err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		slog.Error("ard: marshaling signed manifest failed", "error", err)
		return nil, nil, err
	}
	b = append(b, '\n')

	a.ardSigned.mu.Lock()
	a.ardSigned.base = base
	a.ardSigned.hash = sum
	a.ardSigned.body = b
	a.ardSigned.entries = signedEntries
	if a.ardSigner.expiresAfter > 0 {
		a.ardSigned.expires = now.Add(max(time.Second, a.ardSigner.expiresAfter/2))
	} else {
		a.ardSigned.expires = time.Time{}
	}
	a.ardSigned.mu.Unlock()
	return b, signedEntries, nil
}

// renderStaticSignedARDManifest signs the ARD catalog for a static export base
// without freezing an expiresAt timestamp that a static host cannot refresh.
func (a *App) renderStaticSignedARDManifest(base string) ([]byte, error) {
	unsigned := a.resolvedARDEntries(base)
	now := time.Now().UTC().Truncate(time.Second)
	doc, _, err := a.buildSignedARDManifest(base, unsigned, now, false)
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (a *App) ardEntriesForRegistry(base string) ([]ARDEntry, error) {
	if a.ardSigner != nil {
		pinned := strings.TrimRight(a.Config.BaseURL, "/")
		if pinned == "" {
			return nil, errors.New("signed ARD catalog requires pinned BaseURL")
		}
		_, entries, err := a.signedARDSnapshot(pinned)
		if err != nil {
			return nil, err
		}
		return entries, nil
	}
	return a.resolvedARDEntries(base), nil
}

func (a *App) buildSignedARDManifest(base string, entries []ARDEntry, now time.Time, includeExpiry bool) (map[string]any, []ARDEntry, error) {
	didDomain := a.didWebDomain(base)
	pub := a.ardPublisherDomain(base)
	did := "did:web:" + didDomain
	signedEntries := make([]ARDEntry, 0, len(entries))
	rendered := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		tm, err := a.buildSignedPublisherManifest(e, pub, did, now, includeExpiry)
		if err != nil {
			return nil, nil, err
		}
		if tm != nil {
			e.TrustManifests = append(slices.Clone(e.TrustManifests), *tm)
		}
		signedEntries = append(signedEntries, e)
		rendered = append(rendered, renderARDEntry(e, true))
	}
	doc := a.ardManifestEnvelope(base, rendered)
	if err := a.signARDCatalogDocument(doc, base, now, includeExpiry); err != nil {
		return nil, nil, err
	}
	return doc, signedEntries, nil
}

func (a *App) ardPublisherDomain(base string) string {
	if a.ard != nil && a.ard.Publisher != "" {
		return a.ard.Publisher
	}
	return didWebDomainHost(a.didWebDomain(base))
}

func (a *App) ardAppSlug() string {
	return ardSlug(cmp.Or(a.Config.Name, "app"))
}

func ardSlug(raw string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(raw) {
		switch {
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-':
			b.WriteRune(c)
		case c == ' ' || c == '_' || c == '.' || c == '/':
			b.WriteRune('-')
		}
	}
	return cmp.Or(strings.Trim(b.String(), "-"), "app")
}

func (a *App) buildARDManifest(base string) map[string]any {
	entries := a.resolvedARDEntries(base)
	rendered := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		rendered = append(rendered, renderARDEntry(e, true))
	}
	return a.ardManifestEnvelope(base, rendered)
}

func (a *App) ardManifestEnvelope(base string, rendered []map[string]any) map[string]any {
	cfg := a.ard
	doc := map[string]any{
		"specVersion": cmp.Or(cfg.SpecVersion, ARDSpecVersion),
		"entries":     rendered,
	}
	if cfg.Host != nil {
		h := *cfg.Host
		if h.DocumentationURL != "" {
			h.DocumentationURL = resolveCatalogURL(base, h.DocumentationURL)
		}
		if h.LogoURL != "" {
			h.LogoURL = resolveCatalogURL(base, h.LogoURL)
		}
		if a.ardSigner != nil && h.Identifier == "" {
			h.Identifier = "did:web:" + a.didWebDomain(base)
		}
		doc["host"] = h
	}
	return doc
}

type ardEntryCollector struct {
	out     []ARDEntry
	seenID  map[string]bool
	seenURL map[string]bool
}

func newARDEntryCollector(capHint int) *ardEntryCollector {
	return &ardEntryCollector{
		out:     make([]ARDEntry, 0, capHint),
		seenID:  make(map[string]bool, capHint),
		seenURL: make(map[string]bool, capHint),
	}
}

func (c *ardEntryCollector) addIfNew(e ARDEntry) {
	if c.seenID[e.Identifier] || (e.URL != "" && c.seenURL[e.URL]) {
		return
	}
	c.seenID[e.Identifier] = true
	if e.URL != "" {
		c.seenURL[e.URL] = true
	}
	c.out = append(c.out, e)
}

func (a *App) resolvedAgentPluginMeta(base string) (pluginURL, digest, version string) {
	if a.agentPlugin == nil {
		return "", "", ""
	}
	pluginURL = base + a.agentPlugin.archivePath()
	version = a.agentPlugin.Version
	archive, d, err := a.agentPluginArchive(base)
	if err != nil {
		slog.Warn("ard: building agent plugin archive failed", "plugin", a.agentPlugin.Name, "error", err)
		return pluginURL, "", version
	}
	if len(archive) > 0 {
		digest = d
	}
	return pluginURL, digest, version
}

func resolveExplicitARDEntry(e ARDEntry, base, pluginURL, pluginDigest, pluginVersion string) ARDEntry {
	c := cloneARDEntry(e)
	if c.URL != "" {
		c.URL = resolveCatalogURL(base, c.URL)
	}
	for i := range c.TrustManifests {
		if c.TrustManifests[i].Subject != nil && c.TrustManifests[i].Subject.URL != "" {
			c.TrustManifests[i].Subject.URL = resolveCatalogURL(base, c.TrustManifests[i].Subject.URL)
		}
	}
	if pluginURL != "" && c.URL == pluginURL {
		c.Digest = cmp.Or(c.Digest, pluginDigest)
		c.Version = cmp.Or(c.Version, pluginVersion)
	}
	return c
}

func (a *App) ardListsMCPTools() bool {
	return a.ard != nil && !a.ard.DisableAutoEntries && a.mcpAutoMount && !a.mcpMountDevImplied
}

func (a *App) appendAutoMCPARDEntry(col *ardEntryCollector, base, pub, slug string) {
	if !a.ardListsMCPTools() {
		return
	}
	cardURL := base + "/.well-known/mcp/server-card.json"
	if col.seenURL[cardURL] || col.seenURL[base+"/mcp/server-card"] {
		return
	}
	_, version := a.MCP.ServerInfo()
	col.addIfNew(ARDEntry{
		Identifier:   "urn:air:" + pub + ":mcp/" + slug,
		DisplayName:  a.mcpDisplayName(),
		Type:         ARDTypeMCPServerCard,
		URL:          cardURL,
		Capabilities: a.anonymousMCPToolNames(),
		Description:  a.mcpCardDescription(),
		Version:      version,
	})
}

func (a *App) anonymousMCPToolNames() []string {
	// Attach an empty RolePolicy so CRUD MCP tool gates do not fail open
	// when evaluated outside an HTTP access.Middleware request context.
	anonCtx := access.WithPolicy(context.Background(), access.NewRolePolicy())
	anonymous, err := a.MCP.ListToolsFor(anonCtx)
	if err != nil {
		return nil
	}
	var caps []string
	for _, t := range anonymous {
		if !t.DevImplied() {
			caps = append(caps, t.Name)
		}
	}
	slices.Sort(caps)
	return caps
}

func (a *App) appendAutoAgentSkillARDEntries(col *ardEntryCollector, base, pub string) {
	for _, sk := range a.agentSkills {
		if sk.Name == "" || sk.URL == "" {
			continue
		}
		mediaType := ARDTypeAgentSkillsMD
		if sk.Type == "archive" {
			mediaType = ARDTypeAgentSkillsZip
		}
		col.addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":skill/" + ardSlug(sk.Name),
			DisplayName: sk.Name,
			Type:        mediaType,
			URL:         resolveCatalogURL(base, sk.URL),
			Description: sk.Description,
			Digest:      sk.Digest,
		})
	}
}

func (a *App) resolvedARDEntries(base string) []ARDEntry {
	cfg := a.ard
	col := newARDEntryCollector(len(cfg.Entries) + 5)
	pluginURL, pluginDigest, pluginVersion := a.resolvedAgentPluginMeta(base)
	for _, e := range cfg.Entries {
		c := resolveExplicitARDEntry(e, base, pluginURL, pluginDigest, pluginVersion)
		col.seenID[c.Identifier] = true
		if c.URL != "" {
			col.seenURL[c.URL] = true
		}
		col.out = append(col.out, c)
	}
	if cfg.DisableAutoEntries {
		return col.out
	}

	pub, slug := a.ardPublisherDomain(base), a.ardAppSlug()
	a.appendAutoMCPARDEntry(col, base, pub, slug)
	if name, desc, version, ok := a.uiHostAgentCardSummary(); ok {
		col.addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":agent/" + slug,
			DisplayName: cmp.Or(name, a.mcpDisplayName()),
			Type:        ARDTypeA2AAgentCard,
			URL:         base + "/.well-known/agent-card.json",
			Description: desc,
			Version:     version,
		})
	}
	a.appendAutoAgentSkillARDEntries(col, base, pub)
	if a.agentPlugin != nil && pluginDigest != "" {
		col.addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":plugin/" + a.agentPlugin.Name,
			DisplayName: cmp.Or(a.agentPlugin.DisplayName, a.agentPlugin.Name),
			Type:        ARDTypeAgentPluginsZip,
			URL:         pluginURL,
			Description: a.agentPlugin.Description,
			Version:     pluginVersion,
			Digest:      pluginDigest,
		})
	}
	a.appendAutoRegistryARDEntry(col, base, pub, slug)
	return col.out
}

func (a *App) appendAutoRegistryARDEntry(col *ardEntryCollector, base, pub, slug string) {
	if a.ard.RegistryPath == "" {
		return
	}
	hostName := a.Config.Name
	if a.ard.Host != nil && a.ard.Host.DisplayName != "" {
		hostName = a.ard.Host.DisplayName
	}
	col.addIfNew(ARDEntry{
		Identifier:  "urn:air:" + pub + ":registry/" + slug,
		DisplayName: cmp.Or(hostName, "GoFastr") + " ARD Registry",
		Type:        ARDTypeAIRegistry,
		URL:         base + a.ard.RegistryPath,
		Description: "Agentic Resource Discovery (ARD) search registry.",
	})
}

func (a *App) uiHostAgentCardSummary() (name, desc, version string, ok bool) {
	for _, m := range a.mountables {
		if provider, match := m.(interface {
			AgentCardSummary() (name, desc, version string, ok bool)
		}); match {
			if n, d, v, has := provider.AgentCardSummary(); has {
				return n, d, v, true
			}
		}
	}
	return "", "", "", false
}

func setNonEmptyString(m map[string]any, key, val string) {
	if val != "" {
		m[key] = val
	}
}

func setNonEmptyStrings(m map[string]any, key string, vals []string) {
	if len(vals) > 0 {
		m[key] = vals
	}
}

func renderARDEntry(e ARDEntry, includeRepQueries bool) map[string]any {
	m := make(map[string]any, 12+len(e.Extensions))
	if e.Context != nil {
		m["@context"] = e.Context
	}
	m["identifier"] = e.Identifier
	setNonEmptyString(m, "displayName", e.DisplayName)
	m["type"] = e.Type
	if e.URL != "" {
		m["url"] = e.URL
	} else if e.Data != nil {
		m["data"] = e.Data
	}
	if includeRepQueries {
		setNonEmptyStrings(m, "representativeQueries", e.RepresentativeQueries)
	}
	setNonEmptyStrings(m, "capabilities", e.Capabilities)
	setNonEmptyString(m, "description", e.Description)
	setNonEmptyStrings(m, "tags", e.Tags)
	setNonEmptyString(m, "version", e.Version)
	setNonEmptyString(m, "updatedAt", e.UpdatedAt)
	setNonEmptyString(m, "digest", e.Digest)
	if len(e.Metadata) > 0 {
		m["metadata"] = e.Metadata
	}
	if e.Publisher != nil {
		m["publisher"] = e.Publisher
	}
	if len(e.TrustManifests) > 0 {
		m["trustManifests"] = e.TrustManifests
	}
	maps.Copy(m, e.Extensions)
	return m
}

// --- ARD §5.3 Registry REST API ---

const (
	maxARDFilterClauses   = 32
	maxARDFilterValues    = 64
	maxARDContextPrefixes = 64
	maxARDPathSegments    = 16
	maxARDFacets          = 16
	maxARDQueryTokens     = 64
	maxARDQueryTextBytes  = 2048
)

var errARDBodyTooLarge = errors.New("request body exceeds size limit")

type ardQueryModel struct {
	Context any                        `json:"@context"`
	Text    string                     `json:"text"`
	Filter  map[string]json.RawMessage `json:"filter"`
}

type ardSearchRequest struct {
	Query      *ardQueryModel `json:"query"`
	Federation string         `json:"federation"`
	PageSize   *int           `json:"pageSize"`
	PageToken  string         `json:"pageToken"`
}

type ardExploreRequest struct {
	Query      *ardQueryModel `json:"query"`
	ResultType *struct {
		Facets []ardExploreFacetRequest `json:"facets"`
	} `json:"resultType"`
}

type ardExploreFacetRequest struct {
	Field    string `json:"field"`
	Limit    int    `json:"limit"`
	MinCount int    `json:"minCount"`
}

type ardErrorBody struct {
	ErrorCode string `json:"errorCode"`
	Message   string `json:"message"`
}

func (a *App) writeARDError(w http.ResponseWriter, r *http.Request, status int, payload ardErrorBody) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	a.varyWellKnown(w)
	b, err := json.Marshal(payload)
	if err != nil {
		b = []byte(`{"errorCode":"INTERNAL_ERROR","message":"internal error"}`)
		status = http.StatusInternalServerError
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func (a *App) writeARDDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errARDBodyTooLarge) || bodylimit.TooLarge(err) {
		a.writeARDError(w, r, http.StatusRequestEntityTooLarge, ardErrorBody{
			ErrorCode: "REQUEST_TOO_LARGE",
			Message:   "request body exceeds 1 MiB limit",
		})
		return
	}
	detail := "invalid JSON request body"
	if d := handler.JSONErrorDetail(err); d != nil {
		detail = d.Error()
	}
	a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{
		ErrorCode: "INVALID_ARGUMENT",
		Message:   detail,
	})
}

func (a *App) writeARDJSON(w http.ResponseWriter, r *http.Request, doc any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	a.writeWellKnownJSON(w, r, doc)
}

func decodeARDBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, bodylimit.MaxJSONBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if bodylimit.TooLarge(err) {
			return errARDBodyTooLarge
		}
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return errors.New("request body is empty")
	}
	return handler.UnmarshalStrict(body, dst, handler.UseNumber())
}

type parsedARDSearch struct {
	text          string
	federation    string
	pageSize      int
	offset        int
	queryPrefixes map[string]string
	filters       []ardFilterClause
}

func parseARDJSONRequest[Req, Out any](a *App, w http.ResponseWriter, r *http.Request, validate func(Req) (Out, string)) (Out, bool) {
	var zero Out
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		a.writeARDError(w, r, http.StatusUnsupportedMediaType, ardErrorBody{
			ErrorCode: "UNSUPPORTED_MEDIA_TYPE",
			Message:   "Content-Type must be application/json",
		})
		return zero, false
	}
	var req Req
	if err := decodeARDBody(w, r, &req); err != nil {
		a.writeARDDecodeError(w, r, err)
		return zero, false
	}
	parsed, msg := validate(req)
	if msg != "" {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: msg})
		return zero, false
	}
	return parsed, true
}

func validateARDSearchRequest(req ardSearchRequest) (parsedARDSearch, string) {
	if req.Query == nil || strings.TrimSpace(req.Query.Text) == "" {
		return parsedARDSearch{}, "query.text is required"
	}
	if len(req.Query.Text) > maxARDQueryTextBytes {
		return parsedARDSearch{}, "query.text exceeds maximum length"
	}
	fed := cmp.Or(req.Federation, "auto")
	if fed != "auto" && fed != "referrals" && fed != "none" {
		return parsedARDSearch{}, "federation must be one of auto, referrals, none"
	}
	pageSize, msg := parseARDSearchPageSize(req.PageSize)
	if msg != "" {
		return parsedARDSearch{}, msg
	}
	offset, err := parseARDPageToken(req.PageToken)
	if err != nil {
		return parsedARDSearch{}, "invalid pageToken"
	}
	queryPrefixes, filters, err := parseARDQueryFilterAndContext(req.Query)
	if err != nil {
		return parsedARDSearch{}, err.Error()
	}
	return parsedARDSearch{
		text:          req.Query.Text,
		federation:    fed,
		pageSize:      pageSize,
		offset:        offset,
		queryPrefixes: queryPrefixes,
		filters:       filters,
	}, ""
}

func parseARDSearchPageSize(raw *int) (int, string) {
	if raw == nil {
		return 10, ""
	}
	if *raw < 1 || *raw > 100 {
		return 0, "pageSize must be between 1 and 100"
	}
	return *raw, ""
}

func parseARDQueryFilterAndContext(q *ardQueryModel) (map[string]string, []ardFilterClause, error) {
	if q == nil {
		return nil, nil, nil
	}
	queryPrefixes, err := extractARDContextPrefixes(q.Context)
	if err != nil {
		return nil, nil, err
	}
	filters, err := parseARDFilters(q.Filter)
	if err != nil {
		return nil, nil, err
	}
	return queryPrefixes, filters, nil
}

type scoredARDEntry struct {
	entry ARDEntry
	score int
}

func scoreAndSortARDEntries(entries []ARDEntry, query string) []scoredARDEntry {
	var scored []scoredARDEntry
	for _, e := range entries {
		if sc := scoreARDEntry(e, query); sc > 0 {
			scored = append(scored, scoredARDEntry{entry: e, score: sc})
		}
	}
	slices.SortStableFunc(scored, func(x, y scoredARDEntry) int {
		if c := cmp.Compare(y.score, x.score); c != 0 {
			return c
		}
		return cmp.Compare(x.entry.Identifier, y.entry.Identifier)
	})
	return scored
}

func (a *App) buildARDSearchResponse(base string, req parsedARDSearch, scored []scoredARDEntry) map[string]any {
	start := min(req.offset, len(scored))
	end := min(start+req.pageSize, len(scored))
	sourceURL := base + a.ard.RegistryPath
	results := make([]map[string]any, 0, end-start)
	for _, item := range scored[start:end] {
		m := renderARDEntry(item.entry, false)
		m["score"] = item.score
		m["source"] = sourceURL
		results = append(results, m)
	}
	resp := map[string]any{"results": results}
	if req.federation == "referrals" && len(a.ard.Referrals) > 0 {
		refs := make([]ARDReferral, len(a.ard.Referrals))
		for i, ref := range a.ard.Referrals {
			ref.URL = resolveCatalogURL(base, ref.URL)
			refs[i] = ref
		}
		resp["referrals"] = refs
	}
	if end < len(scored) {
		resp["pageToken"] = encodeARDPageToken(end)
	}
	return resp
}

func (a *App) handleARDSearch(w http.ResponseWriter, r *http.Request) {
	if a.ard == nil {
		http.NotFound(w, r)
		return
	}
	parsed, ok := parseARDJSONRequest(a, w, r, validateARDSearchRequest)
	if !ok {
		return
	}
	base := a.resolveWellKnownBase(r)
	entries, err := a.ardEntriesForRegistry(base)
	if err != nil {
		a.writeARDError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL_ERROR", Message: "failed to prepare catalog entries"})
		return
	}
	// ARD v1.0 §4.6 + §5.3.2: decide SemVer vs updatedAt ordering on each
	// identifier's full unfiltered group, then filter before selecting latest.
	semverGroups := computeARDGroupSemverEligibility(entries)
	filtered, err := applyARDFilters(entries, parsed.filters, parsed.queryPrefixes)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
		return
	}
	if !hasARDVersionFilter(parsed.filters, parsed.queryPrefixes) {
		filtered = selectLatestARDVersions(filtered, semverGroups)
	}
	scored := scoreAndSortARDEntries(filtered, parsed.text)
	a.writeARDJSON(w, r, a.buildARDSearchResponse(base, parsed, scored))
}

type parsedARDFacet struct {
	req  ardExploreFacetRequest
	segs []ardPathSegment
}

type parsedARDExplore struct {
	facets        []parsedARDFacet
	filters       []ardFilterClause
	queryPrefixes map[string]string
	qText         string
}

func parseARDFacetRequests(facets []ardExploreFacetRequest) ([]parsedARDFacet, string) {
	if len(facets) == 0 {
		return nil, "resultType.facets is required"
	}
	if len(facets) > maxARDFacets {
		return nil, "too many facets requested"
	}
	parsed := make([]parsedARDFacet, 0, len(facets))
	for _, fr := range facets {
		pf, msg := parseOneARDFacet(fr)
		if msg != "" {
			return nil, msg
		}
		parsed = append(parsed, pf)
	}
	return parsed, ""
}

func parseOneARDFacet(fr ardExploreFacetRequest) (parsedARDFacet, string) {
	if strings.TrimSpace(fr.Field) == "" {
		return parsedARDFacet{}, "facet field is required"
	}
	if fr.Limit < 0 || fr.MinCount < 0 {
		return parsedARDFacet{}, "facet limit and minCount must be non-negative"
	}
	if !strings.HasPrefix(fr.Field, "$") {
		return parsedARDFacet{req: fr}, ""
	}
	segs, err := parseARDPathProfile(fr.Field)
	if err != nil {
		return parsedARDFacet{}, err.Error()
	}
	return parsedARDFacet{req: fr, segs: segs}, ""
}

func validateARDExploreRequest(req ardExploreRequest) (parsedARDExplore, string) {
	if req.ResultType == nil {
		return parsedARDExplore{}, "resultType.facets is required"
	}
	facets, msg := parseARDFacetRequests(req.ResultType.Facets)
	if msg != "" {
		return parsedARDExplore{}, msg
	}
	out := parsedARDExplore{facets: facets}
	if req.Query == nil {
		return out, ""
	}
	if len(req.Query.Text) > maxARDQueryTextBytes {
		return parsedARDExplore{}, "query.text exceeds maximum length"
	}
	queryPrefixes, filters, err := parseARDQueryFilterAndContext(req.Query)
	if err != nil {
		return parsedARDExplore{}, err.Error()
	}
	out.queryPrefixes = queryPrefixes
	out.filters = filters
	out.qText = strings.TrimSpace(req.Query.Text)
	return out, ""
}

type ardFacetBucket struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

func computeARDFacet(prepared []ardPreparedEntry, pf parsedARDFacet, queryPrefixes map[string]string) map[string]any {
	limit := cmp.Or(pf.req.Limit, 20)
	minCount := cmp.Or(pf.req.MinCount, 1)
	counts := countARDFacetValues(prepared, pf, queryPrefixes)
	var buckets []ardFacetBucket
	for val, cnt := range counts {
		if cnt >= minCount {
			buckets = append(buckets, ardFacetBucket{Value: val, Count: cnt})
		}
	}
	slices.SortFunc(buckets, func(x, y ardFacetBucket) int {
		if c := cmp.Compare(y.Count, x.Count); c != 0 {
			return c
		}
		return cmp.Compare(x.Value, y.Value)
	})
	otherCount := 0
	if len(buckets) > limit {
		for _, b := range buckets[limit:] {
			otherCount += b.Count
		}
		buckets = buckets[:limit]
	}
	if buckets == nil {
		buckets = []ardFacetBucket{}
	}
	return map[string]any{
		"buckets":    buckets,
		"otherCount": otherCount,
	}
}

func countARDFacetValues(prepared []ardPreparedEntry, pf parsedARDFacet, queryPrefixes map[string]string) map[string]int {
	counts := map[string]int{}
	for i := range prepared {
		seenVal := map[string]bool{}
		for _, v := range extractARDValuesPrepared(&prepared[i], pf.req.Field, pf.segs, queryPrefixes) {
			if s, ok := v.(string); ok && s != "" && !seenVal[s] {
				seenVal[s] = true
				counts[s]++
			}
		}
	}
	return counts
}

func filterARDEntriesByQueryText(entries []ARDEntry, qText string) []ARDEntry {
	if qText == "" {
		return entries
	}
	var matched []ARDEntry
	for _, e := range entries {
		if scoreARDEntry(e, qText) > 0 {
			matched = append(matched, e)
		}
	}
	return matched
}

func (a *App) handleARDExplore(w http.ResponseWriter, r *http.Request) {
	if a.ard == nil {
		http.NotFound(w, r)
		return
	}
	parsed, ok := parseARDJSONRequest(a, w, r, validateARDExploreRequest)
	if !ok {
		return
	}
	base := a.resolveWellKnownBase(r)
	entries, err := a.ardEntriesForRegistry(base)
	if err != nil {
		a.writeARDError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL_ERROR", Message: "failed to prepare catalog entries"})
		return
	}
	semverGroups := computeARDGroupSemverEligibility(entries)
	entries, err = applyARDFilters(entries, parsed.filters, parsed.queryPrefixes)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
		return
	}
	if !hasARDVersionFilter(parsed.filters, parsed.queryPrefixes) {
		entries = selectLatestARDVersions(entries, semverGroups)
	}
	entries = filterARDEntriesByQueryText(entries, parsed.qText)

	prepared := make([]ardPreparedEntry, len(entries))
	for i, e := range entries {
		prepared[i] = prepareARDEntry(e)
	}
	facetsOut := make(map[string]any, len(parsed.facets))
	for _, pf := range parsed.facets {
		facetsOut[pf.req.Field] = computeARDFacet(prepared, pf, parsed.queryPrefixes)
	}
	a.writeARDJSON(w, r, map[string]any{
		"resultType": "facets",
		"facets":     facetsOut,
	})
}

func (a *App) handleARDAgents(w http.ResponseWriter, r *http.Request) {
	if a.ard == nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	if q.Has("filter") || q.Has("orderBy") {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "filter and orderBy query parameters are not supported on /agents; use POST /search"})
		return
	}
	pageSize := 50
	if raw := q.Get("pageSize"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "pageSize must be an integer between 1 and 100"})
			return
		}
		pageSize = n
	}
	offset, err := parseARDPageToken(q.Get("pageToken"))
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "invalid pageToken"})
		return
	}

	base := a.resolveWellKnownBase(r)
	entries, err := a.ardEntriesForRegistry(base)
	if err != nil {
		a.writeARDError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL_ERROR", Message: "failed to prepare catalog entries"})
		return
	}
	start := min(offset, len(entries))
	end := min(start+pageSize, len(entries))

	items := make([]map[string]any, 0, end-start)
	for _, e := range entries[start:end] {
		items = append(items, renderARDEntry(e, true))
	}
	resp := map[string]any{
		"items": items,
		"total": len(entries),
	}
	if end < len(entries) {
		resp["pageToken"] = encodeARDPageToken(end)
	}
	a.writeARDJSON(w, r, resp)
}

func encodeARDPageToken(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func parseARDPageToken(tok string) (int, error) {
	if tok == "" {
		return 0, nil
	}
	if len(tok) > 64 {
		return 0, errors.New("pageToken too long")
	}
	b, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(string(b))
	if err != nil || n < 0 {
		return 0, errors.New("negative page token")
	}
	return n, nil
}

// --- ARD §5.3.1 Filters & JSONPath Profile ---

type ardFilterClause struct {
	key    string
	segs   []ardPathSegment
	values []any
}

type ardPreparedEntry struct {
	entry    ARDEntry
	jsonMap  map[string]any
	prefixes map[string]string
}

func prepareARDEntry(e ARDEntry) ardPreparedEntry {
	m := entryAsJSONMap(e)
	pfx, _ := extractARDContextPrefixes(e.Context)
	return ardPreparedEntry{entry: e, jsonMap: m, prefixes: pfx}
}

func isARDFilterScalar(v any) bool {
	switch x := v.(type) {
	case string, bool:
		return true
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		return isValidJCSNumber(x)
	default:
		return false
	}
}

func ardScalarEqual(a, b any) bool {
	switch xa := a.(type) {
	case string:
		xb, ok := b.(string)
		return ok && xa == xb
	case bool:
		xb, ok := b.(bool)
		return ok && xa == xb
	case float64, json.Number:
		fa, okA := ardAsFloat64(a)
		fb, okB := ardAsFloat64(b)
		return okA && okB && fa == fb
	default:
		return false
	}
}

func ardAsFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func parseARDFilters(raw map[string]json.RawMessage) ([]ardFilterClause, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > maxARDFilterClauses {
		return nil, fmt.Errorf("too many filter clauses (max %d)", maxARDFilterClauses)
	}
	clauses := make([]ardFilterClause, 0, len(raw))
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		clause, err := parseOneARDFilter(k, raw[k])
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, clause)
	}
	return clauses, nil
}

func parseOneARDFilter(k string, rawVal json.RawMessage) (ardFilterClause, error) {
	if k == "" {
		return ardFilterClause{}, errors.New("filter key cannot be empty")
	}
	var segs []ardPathSegment
	if strings.HasPrefix(k, "$") {
		var err error
		segs, err = parseARDPathProfile(k)
		if err != nil {
			return ardFilterClause{}, err
		}
	}
	vals, err := decodeARDFilterValues(k, rawVal)
	if err != nil {
		return ardFilterClause{}, err
	}
	return ardFilterClause{key: k, segs: segs, values: vals}, nil
}

func decodeARDFilterValues(k string, rawVal json.RawMessage) ([]any, error) {
	var decoded any
	if err := jsonexact.Unmarshal(rawVal, &decoded); err != nil {
		return nil, fmt.Errorf("filter[%q] has invalid JSON value", k)
	}
	if decoded == nil {
		return nil, fmt.Errorf("filter[%q] value cannot be null", k)
	}
	if isARDFilterScalar(decoded) {
		return []any{decoded}, nil
	}
	arr, ok := decoded.([]any)
	if !ok {
		return nil, fmt.Errorf("filter[%q] value must be a JSON scalar or array of JSON scalars", k)
	}
	if len(arr) > maxARDFilterValues {
		return nil, fmt.Errorf("filter[%q] exceeds maximum of %d values", k, maxARDFilterValues)
	}
	for _, elem := range arr {
		if !isARDFilterScalar(elem) {
			return nil, fmt.Errorf("filter[%q] array elements must be non-null JSON scalars", k)
		}
	}
	return arr, nil
}

const ardVersionTermIRI = "https://agenticresourcediscovery.org/ns#version"

func hasARDVersionFilter(clauses []ardFilterClause, queryPrefixes map[string]string) bool {
	for _, c := range clauses {
		if len(c.segs) == 0 {
			if expandARDTerm(c.key, queryPrefixes) == ardVersionTermIRI {
				return true
			}
			continue
		}
		if len(c.segs) == 1 && !c.segs[0].wildcard && expandARDTerm(c.segs[0].name, queryPrefixes) == ardVersionTermIRI {
			return true
		}
	}
	return false
}

func applyARDFilters(entries []ARDEntry, clauses []ardFilterClause, queryPrefixes map[string]string) ([]ARDEntry, error) {
	if len(clauses) == 0 {
		return entries, nil
	}
	var out []ARDEntry
	for _, e := range entries {
		pe := prepareARDEntry(e)
		if matchesAllARDFilters(&pe, clauses, queryPrefixes) {
			out = append(out, e)
		}
	}
	return out, nil
}

func matchesAllARDFilters(pe *ardPreparedEntry, clauses []ardFilterClause, queryPrefixes map[string]string) bool {
	for _, c := range clauses {
		if !matchesARDFilter(pe, c, queryPrefixes) {
			return false
		}
	}
	return true
}

func matchesARDFilter(pe *ardPreparedEntry, c ardFilterClause, queryPrefixes map[string]string) bool {
	if len(c.values) == 0 {
		return false
	}
	vals := extractARDValuesPrepared(pe, c.key, c.segs, queryPrefixes)
	for _, node := range vals {
		for _, want := range c.values {
			if ardScalarEqual(node, want) {
				return true
			}
		}
	}
	return false
}

func extractARDValuesPrepared(pe *ardPreparedEntry, key string, segs []ardPathSegment, queryPrefixes map[string]string) []any {
	if key == "publisher" {
		if pub, ok := ardURNPublisher(pe.entry.Identifier); ok {
			return []any{pub}
		}
		return nil
	}
	if len(segs) > 0 {
		return walkARDPath(pe, segs, queryPrefixes)
	}
	val, ok := resolveEntryMember(pe.jsonMap, pe.prefixes, key, queryPrefixes)
	if !ok {
		return nil
	}
	if arr, isArr := val.([]any); isArr {
		return arr
	}
	return []any{val}
}

func walkARDPath(pe *ardPreparedEntry, segs []ardPathSegment, queryPrefixes map[string]string) []any {
	firstVal, ok := resolveEntryMember(pe.jsonMap, pe.prefixes, segs[0].name, queryPrefixes)
	if !ok {
		return nil
	}
	nodes := []any{firstVal}
	for _, seg := range segs[1:] {
		nodes = stepARDPathNodes(nodes, seg)
		if len(nodes) == 0 {
			break
		}
	}
	return nodes
}

func stepARDPathNodes(nodes []any, seg ardPathSegment) []any {
	var next []any
	for _, n := range nodes {
		if seg.wildcard {
			next = appendWildcardChildren(next, n)
		} else if obj, ok := n.(map[string]any); ok {
			if child, exists := obj[seg.name]; exists {
				next = append(next, child)
			}
		}
	}
	return next
}

func appendWildcardChildren(dst []any, node any) []any {
	switch x := node.(type) {
	case []any:
		return append(dst, x...)
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			dst = append(dst, x[k])
		}
	}
	return dst
}

func entryAsJSONMap(e ARDEntry) map[string]any {
	b, err := json.Marshal(renderARDEntry(e, true))
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := jsonexact.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}

func resolveEntryMember(entryMap map[string]any, entryPrefixes map[string]string, term string, queryPrefixes map[string]string) (any, bool) {
	_, qAliased := queryPrefixes[term]
	_, eAliased := entryPrefixes[term]
	if !strings.Contains(term, ":") && !qAliased && !eAliased {
		if v, ok := entryMap[term]; ok {
			return v, true
		}
	}
	wantIRI := expandARDTerm(term, queryPrefixes)
	for _, k := range slices.Sorted(maps.Keys(entryMap)) {
		if k == "@context" {
			continue
		}
		if expandARDTerm(k, entryPrefixes) == wantIRI {
			return entryMap[k], true
		}
	}
	return nil, false
}

func expandARDTerm(term string, prefixes map[string]string) string {
	cur := term
	for range 8 {
		if pfx, local, ok := strings.Cut(cur, ":"); ok {
			if ns, found := prefixes[pfx]; found {
				return ns + local
			}
			return cur
		}
		target, found := prefixes[cur]
		if !found || target == cur {
			break
		}
		cur = target
	}
	return "https://agenticresourcediscovery.org/ns#" + cur
}

func extractARDContextPrefixes(ctx any) (map[string]string, error) {
	if ctx == nil {
		return nil, nil
	}
	out := map[string]string{}
	if err := walkARDContextPrefixes(ctx, 0, out); err != nil {
		return nil, err
	}
	return out, nil
}

func walkARDContextPrefixes(v any, depth int, out map[string]string) error {
	if depth > 8 {
		return errors.New("@context nesting too deep")
	}
	switch x := v.(type) {
	case string:
		if x == ARDBaseContext {
			if len(out) >= maxARDContextPrefixes {
				return fmt.Errorf("@context exceeds maximum of %d prefix mappings", maxARDContextPrefixes)
			}
			out["ard"] = "https://agenticresourcediscovery.org/ns#"
		}
	case map[string]any:
		return addARDContextAnyMap(x, out)
	case map[string]string:
		return addARDContextStringMap(x, out)
	case []any:
		return walkARDContextList(x, depth, out)
	case []string:
		return walkARDContextList(x, depth, out)
	}
	return nil
}

func walkARDContextList[T any](list []T, depth int, out map[string]string) error {
	for _, elem := range list {
		if err := walkARDContextPrefixes(elem, depth+1, out); err != nil {
			return err
		}
	}
	return nil
}

func addARDContextAnyMap(m map[string]any, out map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		val := m[k]
		if s, ok := val.(string); ok {
			if len(out) >= maxARDContextPrefixes {
				return fmt.Errorf("@context exceeds maximum of %d prefix mappings", maxARDContextPrefixes)
			}
			out[k] = s
		}
	}
	return nil
}

func addARDContextStringMap(m map[string]string, out map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if len(out) >= maxARDContextPrefixes {
			return fmt.Errorf("@context exceeds maximum of %d prefix mappings", maxARDContextPrefixes)
		}
		out[k] = m[k]
	}
	return nil
}

type ardPathSegment struct {
	name     string
	wildcard bool
}

// parseARDPathProfile parses a JSONPath expression in the ARD Filter Path
// Profile (§5.3.1): root '$' followed by 1..maxARDPathSegments child segments
// each carrying a single name selector (.name, ['name'], ["name"]) or wildcard
// selector (.*, [*]). The first segment MUST be a name selector.
func parseARDPathProfile(path string) ([]ardPathSegment, error) {
	if len(path) < 2 || path[0] != '$' {
		return nil, fmt.Errorf("invalid JSONPath filter %q: must start with $ and carry at least one segment", path)
	}
	rest := path[1:]
	var segs []ardPathSegment
	for len(rest) > 0 {
		if len(segs) >= maxARDPathSegments {
			return nil, fmt.Errorf("JSONPath filter %q exceeds maximum of %d segments", path, maxARDPathSegments)
		}
		seg, next, err := parseARDPathSegment(path, rest)
		if err != nil {
			return nil, err
		}
		segs = append(segs, seg)
		rest = next
	}
	if len(segs) == 0 || segs[0].wildcard {
		return nil, fmt.Errorf("invalid JSONPath filter %q: first segment must be a name selector", path)
	}
	return segs, nil
}

func parseARDPathSegment(fullPath, rest string) (ardPathSegment, string, error) {
	switch rest[0] {
	case '.':
		return parseARDDotSegment(fullPath, rest)
	case '[':
		return parseARDBracketSegment(fullPath, rest[1:])
	default:
		return ardPathSegment{}, "", fmt.Errorf("invalid JSONPath filter %q: unexpected character %q", fullPath, rest[0])
	}
}

func parseARDDotSegment(fullPath, rest string) (ardPathSegment, string, error) {
	if strings.HasPrefix(rest, "..") {
		return ardPathSegment{}, "", fmt.Errorf("unsupported JSONPath filter %q: descendant segments are outside the ARD Filter Path Profile", fullPath)
	}
	rest = rest[1:]
	if len(rest) == 0 {
		return ardPathSegment{}, "", fmt.Errorf("invalid JSONPath filter %q: trailing dot", fullPath)
	}
	if rest[0] == '*' {
		return ardPathSegment{wildcard: true}, rest[1:], nil
	}
	end, err := scanARDShorthandName(fullPath, rest)
	if err != nil {
		return ardPathSegment{}, "", err
	}
	return ardPathSegment{name: rest[:end]}, rest[end:], nil
}

func scanARDShorthandName(fullPath, rest string) (int, error) {
	end := 0
	for i, r := range rest {
		if i == 0 && !(unicode.IsLetter(r) || r == '_') {
			return 0, fmt.Errorf("invalid JSONPath filter %q: invalid shorthand name", fullPath)
		}
		if i > 0 && !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
			break
		}
		end = i + utf8.RuneLen(r)
	}
	if end == 0 {
		return 0, fmt.Errorf("invalid JSONPath filter %q: expected segment name", fullPath)
	}
	return end, nil
}

func parseARDBracketSegment(fullPath, rest string) (ardPathSegment, string, error) {
	if strings.HasPrefix(rest, "*]") {
		return ardPathSegment{wildcard: true}, rest[2:], nil
	}
	if len(rest) == 0 || (rest[0] != '\'' && rest[0] != '"') {
		return ardPathSegment{}, "", fmt.Errorf("unsupported JSONPath filter %q: bracketed selector must be wildcard or quoted name", fullPath)
	}
	name, next, err := scanARDQuotedBracket(fullPath, rest[0], rest[1:])
	if err != nil {
		return ardPathSegment{}, "", err
	}
	return ardPathSegment{name: name}, next, nil
}

func scanARDQuotedBracket(fullPath string, quote byte, rest string) (string, string, error) {
	var sb strings.Builder
	for i := 0; i < len(rest); i++ {
		if rest[i] == '\\' {
			r, next, err := decodeARDJSONPathEscape(fullPath, quote, rest, i)
			if err != nil {
				return "", "", err
			}
			sb.WriteRune(r)
			i = next - 1
			continue
		}
		if rest[i] == quote {
			if i+1 >= len(rest) || rest[i+1] != ']' {
				return "", "", fmt.Errorf("invalid JSONPath filter %q: expected ']'", fullPath)
			}
			return sb.String(), rest[i+2:], nil
		}
		sb.WriteByte(rest[i])
	}
	return "", "", fmt.Errorf("invalid JSONPath filter %q: unterminated bracketed selector", fullPath)
}

func decodeARDJSONPathEscape(fullPath string, quote byte, rest string, i int) (rune, int, error) {
	if i+1 >= len(rest) {
		return 0, 0, fmt.Errorf("invalid JSONPath filter %q: trailing escape", fullPath)
	}
	esc := rest[i+1]
	switch esc {
	case quote, '\\', '/':
		return rune(esc), i + 2, nil
	case 'b':
		return '\b', i + 2, nil
	case 'f':
		return '\f', i + 2, nil
	case 'n':
		return '\n', i + 2, nil
	case 'r':
		return '\r', i + 2, nil
	case 't':
		return '\t', i + 2, nil
	case 'u':
		return decodeARDJSONPathUnicode(fullPath, rest, i)
	default:
		return 0, 0, fmt.Errorf("invalid JSONPath filter %q: unsupported escape \\%c", fullPath, esc)
	}
}

func decodeARDJSONPathUnicode(fullPath, rest string, i int) (rune, int, error) {
	u1, err := parseARDHex4(fullPath, rest, i+2)
	if err != nil {
		return 0, 0, err
	}
	next := i + 6
	if !utf16.IsSurrogate(rune(u1)) {
		return rune(u1), next, nil
	}
	if u1 < 0xD800 || u1 > 0xDBFF || next+6 > len(rest) || rest[next] != '\\' || rest[next+1] != 'u' {
		return 0, 0, fmt.Errorf("invalid JSONPath filter %q: unpaired surrogate escape", fullPath)
	}
	u2, err := parseARDHex4(fullPath, rest, next+2)
	if err != nil || u2 < 0xDC00 || u2 > 0xDFFF {
		return 0, 0, fmt.Errorf("invalid JSONPath filter %q: invalid low surrogate escape", fullPath)
	}
	return utf16.DecodeRune(rune(u1), rune(u2)), next + 6, nil
}

func parseARDHex4(fullPath, s string, off int) (uint16, error) {
	if off+4 > len(s) {
		return 0, fmt.Errorf("invalid JSONPath filter %q: truncated \\u escape", fullPath)
	}
	v, err := strconv.ParseUint(s[off:off+4], 16, 16)
	if err != nil {
		return 0, fmt.Errorf("invalid JSONPath filter %q: invalid \\u hex digits", fullPath)
	}
	return uint16(v), nil
}

func ardURNPublisher(identifier string) (string, bool) {
	rest, ok := strings.CutPrefix(identifier, "urn:air:")
	if !ok {
		return "", false
	}
	pub, after, ok := strings.Cut(rest, ":")
	if !ok || pub == "" || after == "" {
		return "", false
	}
	return pub, true
}

// --- ARD §4.6 Version Ordering ---

func computeARDGroupSemverEligibility(entries []ARDEntry) map[string]bool {
	eligible := make(map[string]bool, len(entries))
	for _, e := range entries {
		if _, seen := eligible[e.Identifier]; !seen {
			eligible[e.Identifier] = true
		}
		if eligible[e.Identifier] {
			if _, ok := parseARDSemver(e.Version); !ok {
				eligible[e.Identifier] = false
			}
		}
	}
	return eligible
}

func selectLatestARDVersions(entries []ARDEntry, semverGroups map[string]bool) []ARDEntry {
	groups := map[string][]ARDEntry{}
	var order []string
	for _, e := range entries {
		if _, exists := groups[e.Identifier]; !exists {
			order = append(order, e.Identifier)
		}
		groups[e.Identifier] = append(groups[e.Identifier], e)
	}
	out := make([]ARDEntry, 0, len(order))
	for _, id := range order {
		grp := groups[id]
		if len(grp) == 1 {
			out = append(out, grp[0])
			continue
		}
		out = append(out, pickLatestARDEntry(grp, semverGroups[id]))
	}
	return out
}

func pickLatestARDEntry(grp []ARDEntry, useSemver bool) ARDEntry {
	if useSemver {
		if best, ok := pickLatestBySemver(grp); ok {
			return best
		}
	}
	if best, ok := pickLatestByUpdatedAt(grp); ok {
		return best
	}
	return grp[0]
}

func pickLatestBySemver(grp []ARDEntry) (ARDEntry, bool) {
	parsed := make([]ardSemver, len(grp))
	for i, e := range grp {
		sv, ok := parseARDSemver(e.Version)
		if !ok {
			return ARDEntry{}, false
		}
		parsed[i] = sv
	}
	best := 0
	for i := 1; i < len(grp); i++ {
		if compareARDSemver(parsed[i], parsed[best]) > 0 {
			best = i
		}
	}
	return grp[best], true
}

func pickLatestByUpdatedAt(grp []ARDEntry) (ARDEntry, bool) {
	parsed := make([]time.Time, len(grp))
	for i, e := range grp {
		ts, err := parseARDRFC3339(e.UpdatedAt)
		if err != nil {
			return ARDEntry{}, false
		}
		parsed[i] = ts
	}
	best := 0
	for i := 1; i < len(grp); i++ {
		if parsed[i].After(parsed[best]) {
			best = i
		}
	}
	return grp[best], true
}

type ardSemver struct {
	major, minor, patch int
	prerelease          []string
}

func isSemverIdentChar(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '-'
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareASCIIDigits(a, b string) int {
	if len(a) != len(b) {
		return cmp.Compare(len(a), len(b))
	}
	return cmp.Compare(a, b)
}

func isValidSemverIdentList(s string, rejectLeadingZeroNumeric bool) ([]string, bool) {
	if s == "" {
		return nil, false
	}
	ids := strings.Split(s, ".")
	for _, id := range ids {
		if !isValidSemverIdent(id, rejectLeadingZeroNumeric) {
			return nil, false
		}
	}
	return ids, true
}

func isValidSemverIdent(id string, rejectLeadingZeroNumeric bool) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		if !isSemverIdentChar(id[i]) {
			return false
		}
	}
	return !rejectLeadingZeroNumeric || !isASCIIDigits(id) || len(id) == 1 || id[0] != '0'
}

func parseSemverCore(core string) ([3]int, bool) {
	var nums [3]int
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return nums, false
	}
	for i, p := range parts {
		if !isASCIIDigits(p) || (len(p) > 1 && p[0] == '0') {
			return nums, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nums, false
		}
		nums[i] = n
	}
	return nums, true
}

func parseARDSemver(s string) (ardSemver, bool) {
	if s == "" {
		return ardSemver{}, false
	}
	core, build, hasBuild := strings.Cut(s, "+")
	if hasBuild {
		if _, ok := isValidSemverIdentList(build, false); !ok {
			return ardSemver{}, false
		}
	}
	core, pre, hasPre := strings.Cut(core, "-")
	nums, ok := parseSemverCore(core)
	if !ok {
		return ardSemver{}, false
	}
	sv := ardSemver{major: nums[0], minor: nums[1], patch: nums[2]}
	if hasPre {
		ids, ok := isValidSemverIdentList(pre, true)
		if !ok {
			return ardSemver{}, false
		}
		sv.prerelease = ids
	}
	return sv, true
}

func compareARDSemver(a, b ardSemver) int {
	if c := cmp.Compare(a.major, b.major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.minor, b.minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.patch, b.patch); c != 0 {
		return c
	}
	if len(a.prerelease) == 0 && len(b.prerelease) == 0 {
		return 0
	}
	if len(a.prerelease) == 0 {
		return 1
	}
	if len(b.prerelease) == 0 {
		return -1
	}
	n := min(len(a.prerelease), len(b.prerelease))
	for i := range n {
		pa, pb := a.prerelease[i], b.prerelease[i]
		if pa == pb {
			continue
		}
		numA := isASCIIDigits(pa)
		numB := isASCIIDigits(pb)
		switch {
		case numA && numB:
			return compareASCIIDigits(pa, pb)
		case numA:
			return -1
		case numB:
			return 1
		default:
			return cmp.Compare(pa, pb)
		}
	}
	return cmp.Compare(len(a.prerelease), len(b.prerelease))
}

func parseARDRFC3339(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	hasOffset := strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "z") ||
		(len(s) >= 6 && (s[len(s)-6] == '+' || s[len(s)-6] == '-') && s[len(s)-3] == ':')
	if !hasOffset {
		return time.Time{}, errors.New("missing UTC offset")
	}
	return time.Parse(time.RFC3339Nano, s)
}

// --- Lexical relevance scoring for POST /search (0..100) ---

func scoreRepresentativeQueries(queries []string, q string, tokens []string) int {
	score := 0
	for _, rq := range queries {
		lrq := asciicase.Lower(rq)
		if lrq == q {
			return 100
		}
		if strings.Contains(lrq, q) || strings.Contains(q, lrq) {
			score = max(score, 90)
		}
		score = max(score, tokenOverlapScore(tokens, ardTokens(lrq, 0), 85))
	}
	return score
}

func ardEntryCorpus(e ARDEntry, name, desc string) []string {
	var corpus []string
	for _, text := range []string{name, desc, e.Identifier, e.Type} {
		corpus = append(corpus, ardTokens(text, 0)...)
	}
	for _, list := range [][]string{e.Capabilities, e.Tags, e.RepresentativeQueries} {
		for _, item := range list {
			corpus = append(corpus, ardTokens(item, 0)...)
		}
	}
	return corpus
}

func scoreARDEntry(e ARDEntry, query string) int {
	q := asciicase.Lower(strings.TrimSpace(query))
	if q == "" {
		return 0
	}
	tokens := ardTokens(q, maxARDQueryTokens)
	if len(tokens) == 0 {
		return 0
	}
	score := scoreRepresentativeQueries(e.RepresentativeQueries, q, tokens)
	if score == 100 {
		return 100
	}
	name := asciicase.Lower(e.DisplayName)
	desc := asciicase.Lower(e.Description)
	if name != "" && strings.Contains(name, q) {
		score = max(score, 80)
	}
	if desc != "" && strings.Contains(desc, q) {
		score = max(score, 70)
	}
	score = max(score, tokenOverlapScore(tokens, ardEntryCorpus(e, name, desc), 75))
	return min(score, 100)
}

func matchesDocTokenPrefix(qt string, docSet map[string]bool) bool {
	if len(qt) < 3 {
		return false
	}
	for dt := range docSet {
		if len(dt) >= 3 && (strings.HasPrefix(dt, qt) || strings.HasPrefix(qt, dt)) {
			return true
		}
	}
	return false
}

func tokenOverlapScore(queryTokens, docTokens []string, ceiling int) int {
	if len(queryTokens) == 0 || len(docTokens) == 0 {
		return 0
	}
	docSet := make(map[string]bool, len(docTokens))
	for _, t := range docTokens {
		docSet[t] = true
	}
	hits := 0
	for _, qt := range queryTokens {
		if docSet[qt] || matchesDocTokenPrefix(qt, docSet) {
			hits++
		}
	}
	if hits == 0 {
		return 0
	}
	return max(1, (hits*ceiling)/len(queryTokens))
}

func ardTokens(s string, limit int) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range asciicase.Lower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
			if limit > 0 && len(out) >= limit {
				return out
			}
		}
	}
	flush()
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}
