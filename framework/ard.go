package framework

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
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
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/jcs"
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
		out.Metadata = make(map[string]any, len(e.Metadata))
		for k, v := range e.Metadata {
			out.Metadata[k] = v
		}
	}
	if e.Publisher != nil {
		p := *e.Publisher
		out.Publisher = &p
	}
	if e.TrustManifests != nil {
		out.TrustManifests = make([]ARDTrustManifest, len(e.TrustManifests))
		for i, tm := range e.TrustManifests {
			c := tm
			if tm.Subject != nil {
				s := *tm.Subject
				if tm.Subject.ExtensionDigests != nil {
					s.ExtensionDigests = make(map[string]string, len(tm.Subject.ExtensionDigests))
					for k, v := range tm.Subject.ExtensionDigests {
						s.ExtensionDigests[k] = v
					}
				}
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
				c.Attestations = make([]ARDAttestation, len(tm.Attestations))
				for j, att := range tm.Attestations {
					ac := att
					if att.Size != nil {
						sz := *att.Size
						ac.Size = &sz
					}
					c.Attestations[j] = ac
				}
			}
			c.Provenance = slices.Clone(tm.Provenance)
			if tm.Extensions != nil {
				c.Extensions = deepCloneJSONMap(tm.Extensions)
			}
			out.TrustManifests[i] = c
		}
	}
	if e.Extensions != nil {
		out.Extensions = deepCloneJSONMap(e.Extensions)
	}
	return out
}

func deepCloneJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	return deepCloneJSONMapSeen(in, map[uintptr]bool{})
}

func deepCloneJSONMapSeen(in map[string]any, seen map[uintptr]bool) map[string]any {
	if in == nil {
		return nil
	}
	ptr := reflect.ValueOf(in).Pointer()
	if ptr != 0 {
		if seen[ptr] {
			panic("framework.WithARD: cyclic value is not valid JSON")
		}
		seen[ptr] = true
		defer delete(seen, ptr)
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = deepCloneJSONValueSeen(v, seen)
	}
	return out
}

func deepCloneJSONValue(v any) any {
	return deepCloneJSONValueSeen(v, map[uintptr]bool{})
}

func deepCloneJSONValueSeen(v any, seen map[uintptr]bool) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case json.RawMessage:
		if x == nil {
			return nil
		}
		return append(json.RawMessage(nil), x...)
	case []byte:
		if x == nil {
			return nil
		}
		return bytes.Clone(x)
	case map[string]any:
		return deepCloneJSONMapSeen(x, seen)
	case map[string]string:
		return maps.Clone(x)
	case []any:
		if x == nil {
			return nil
		}
		ptr := reflect.ValueOf(x).Pointer()
		if ptr != 0 && len(x) > 0 {
			if seen[ptr] {
				panic("framework.WithARD: cyclic value is not valid JSON")
			}
			seen[ptr] = true
			defer delete(seen, ptr)
		}
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = deepCloneJSONValueSeen(elem, seen)
		}
		return out
	case []string:
		return slices.Clone(x)
	case time.Time:
		return x
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Map:
		if rv.IsNil() || rv.Type().Key().Kind() != reflect.String {
			return v
		}
		ptr := rv.Pointer()
		if ptr != 0 {
			if seen[ptr] {
				panic("framework.WithARD: cyclic value is not valid JSON")
			}
			seen[ptr] = true
			defer delete(seen, ptr)
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out[iter.Key().String()] = deepCloneJSONValueSeen(iter.Value().Interface(), seen)
		}
		return out
	case reflect.Slice:
		if rv.IsNil() {
			return v
		}
		ptr := rv.Pointer()
		if ptr != 0 && rv.Len() > 0 {
			if seen[ptr] {
				panic("framework.WithARD: cyclic value is not valid JSON")
			}
			seen[ptr] = true
			defer delete(seen, ptr)
		}
		out := make([]any, rv.Len())
		for i := range rv.Len() {
			out[i] = deepCloneJSONValueSeen(rv.Index(i).Interface(), seen)
		}
		return out
	case reflect.Pointer:
		if rv.IsNil() {
			return nil
		}
		ptr := rv.Pointer()
		if seen[ptr] {
			panic("framework.WithARD: cyclic value is not valid JSON")
		}
		seen[ptr] = true
		defer delete(seen, ptr)
		if rv.Elem().Kind() == reflect.Struct {
			if b, err := json.Marshal(v); err == nil {
				var detached any
				if err := jsonexact.Unmarshal(b, &detached); err == nil {
					return detached
				}
			}
			return v
		}
		return deepCloneJSONValueSeen(rv.Elem().Interface(), seen)
	case reflect.Struct:
		if b, err := json.Marshal(v); err == nil {
			var detached any
			if err := jsonexact.Unmarshal(b, &detached); err == nil {
				return detached
			}
		}
		return v
	default:
		return v
	}
}

func validateARDConfig(cfg *ARDConfig) {
	if cfg.Publisher != "" {
		if !isStrictDNSName(cfg.Publisher) || cfg.Publisher == "localhost" {
			panic("framework.WithARD: Publisher must be a valid DNS domain name")
		}
	}
	if cfg.Host != nil {
		if strings.TrimSpace(cfg.Host.DisplayName) == "" {
			panic("framework.WithARD: Host.DisplayName is required when Host is set")
		}
		if !utf8.ValidString(cfg.Host.DisplayName) {
			panic("framework.WithARD: Host.DisplayName must be valid UTF-8")
		}
		validateWellKnownURL("framework.WithARD", "Host.DocumentationURL", cfg.Host.DocumentationURL)
		validateWellKnownURL("framework.WithARD", "Host.LogoURL", cfg.Host.LogoURL)
	}
	validateWellKnownRoutePath("framework.WithARD", "RegistryPath", cfg.RegistryPath)
	for i := range cfg.Referrals {
		r := &cfg.Referrals[i]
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

	type idState struct {
		unversioned bool
		versions    map[string]bool
	}
	seen := make(map[string]*idState, len(cfg.Entries))
	for i, e := range cfg.Entries {
		validateARDEntry(i, e)
		st := seen[e.Identifier]
		if st == nil {
			st = &idState{versions: map[string]bool{}}
			seen[e.Identifier] = st
		}
		if e.Version == "" {
			if st.unversioned || len(st.versions) > 0 {
				panic(fmt.Sprintf("framework.WithARD: Entries[%d] (%s): an entry without Version must be the only entry with its Identifier", i, e.Identifier))
			}
			st.unversioned = true
		} else {
			if st.unversioned || st.versions[e.Version] {
				panic(fmt.Sprintf("framework.WithARD: Entries[%d] (%s): duplicate (Identifier, Version) pair (%q)", i, e.Identifier, e.Version))
			}
			st.versions[e.Version] = true
		}
	}
}

func validateARDEntry(idx int, e ARDEntry) {
	prefix := fmt.Sprintf("framework.WithARD: Entries[%d]", idx)
	if !isValidAbsoluteURI(e.Identifier) {
		panic(prefix + ": Identifier must be a valid absolute URI")
	}
	if !utf8.ValidString(e.Identifier) || !utf8.ValidString(e.DisplayName) || !utf8.ValidString(e.Description) {
		panic(prefix + ": Identifier, DisplayName, and Description must be valid UTF-8")
	}
	for _, s := range e.Capabilities {
		if !utf8.ValidString(s) {
			panic(prefix + ".Capabilities: invalid UTF-8")
		}
	}
	for _, s := range e.Tags {
		if !utf8.ValidString(s) {
			panic(prefix + ".Tags: invalid UTF-8")
		}
	}
	for _, s := range e.RepresentativeQueries {
		if !utf8.ValidString(s) {
			panic(prefix + ".RepresentativeQueries: invalid UTF-8")
		}
	}
	if strings.TrimSpace(e.Type) == "" {
		panic(prefix + ": Type is required")
	}
	hasURL := e.URL != ""
	hasData := e.Data != nil
	if hasURL == hasData {
		panic(prefix + ": exactly one of URL or Data must be set")
	}
	if hasURL {
		validateWellKnownURL("framework.WithARD", prefix+".URL", e.URL)
	}
	if hasData {
		validateJCSValue(prefix+".Data", e.Data)
	}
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
	if e.Publisher != nil {
		if strings.TrimSpace(e.Publisher.Identifier) == "" || strings.TrimSpace(e.Publisher.DisplayName) == "" {
			panic(prefix + ".Publisher: Identifier and DisplayName are required")
		}
	}
	for j, tm := range e.TrustManifests {
		tp := fmt.Sprintf("%s.TrustManifests[%d]", prefix, j)
		if !isValidAbsoluteURI(tm.Contributor) {
			panic(tp + ": Contributor must be an absolute URI")
		}
		if tm.Subject != nil {
			if strings.TrimSpace(tm.Subject.Identifier) == "" || strings.TrimSpace(tm.Subject.Type) == "" {
				panic(tp + ".Subject: Identifier and Type are required")
			}
			if tm.Subject.Identifier != e.Identifier || tm.Subject.Type != e.Type {
				panic(tp + ".Subject: Identifier and Type must match the parent entry")
			}
			if tm.Subject.Digest == "" && tm.Subject.URL == "" {
				panic(tp + ".Subject: at least one of Digest or URL is required")
			}
			if tm.Subject.URL != "" {
				validateWellKnownURL("framework.WithARD", tp+".Subject.URL", tm.Subject.URL)
			}
			if tm.Subject.Version != "" && tm.Subject.Version != e.Version {
				panic(tp + ".Subject.Version: must equal entry Version when set")
			}
		}
		if tm.Signature != nil {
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
		if tm.AdditionalSignatures != nil {
			validateJCSValue(tp+".AdditionalSignatures", tm.AdditionalSignatures)
		}
		if tm.TrustSchema != nil {
			if strings.TrimSpace(tm.TrustSchema.Identifier) == "" || strings.TrimSpace(tm.TrustSchema.Version) == "" {
				panic(tp + ".TrustSchema: Identifier and Version are required")
			}
		}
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
	for _, k := range slices.Sorted(maps.Keys(e.Extensions)) {
		if ardReservedEntryKeys[k] {
			panic(fmt.Sprintf("%s.Extensions[%q]: collides with core ARD entry term", prefix, k))
		}
		validateJCSValue(fmt.Sprintf("%s.Extensions[%q]", prefix, k), e.Extensions[k])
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
	switch x := v.(type) {
	case string:
		if !utf8.ValidString(x) {
			panic(field + ": contains invalid UTF-8")
		}
		return
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			panic(field + ": contains non-finite float")
		}
		return
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			panic(field + ": contains non-finite float")
		}
		return
	case bool, int8, int16, int32, uint8, uint16, uint32:
		return
	case int:
		if int64(x) < -maxSafeJCSInt64 || int64(x) > maxSafeJCSInt64 {
			panic(field + ": integer exceeds IEEE 754 / I-JSON safe range (±(2^53-1))")
		}
		return
	case int64:
		if x < -maxSafeJCSInt64 || x > maxSafeJCSInt64 {
			panic(field + ": integer exceeds IEEE 754 / I-JSON safe range (±(2^53-1))")
		}
		return
	case uint:
		if uint64(x) > maxSafeJCSInt64 {
			panic(field + ": integer exceeds IEEE 754 / I-JSON safe range (2^53-1)")
		}
		return
	case uint64:
		if x > maxSafeJCSInt64 {
			panic(field + ": integer exceeds IEEE 754 / I-JSON safe range (2^53-1)")
		}
		return
	case json.Number:
		if !isValidJCSNumber(x) {
			panic(field + ": json.Number is invalid or outside I-JSON safe integer range")
		}
		return
	case json.RawMessage:
		if _, err := jcs.CanonicalizeJSON(x); err != nil {
			panic(fmt.Sprintf("%s: raw JSON is not JCS-canonicalizable: %v", field, err))
		}
		var decoded any
		if err := jsonexact.Unmarshal(x, &decoded); err != nil {
			panic(fmt.Sprintf("%s: invalid raw JSON: %v", field, err))
		}
		validateJCSValue(field, decoded)
		return
	case []byte:
		return
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if !utf8.ValidString(k) {
				panic(field + ": map key contains invalid UTF-8")
			}
			validateJCSValue(field+"."+k, x[k])
		}
		return
	case map[string]string:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if !utf8.ValidString(k) || !utf8.ValidString(x[k]) {
				panic(field + ": map contains invalid UTF-8")
			}
		}
		return
	case []any:
		for i, elem := range x {
			validateJCSValue(fmt.Sprintf("%s[%d]", field, i), elem)
		}
		return
	case []string:
		for i, elem := range x {
			if !utf8.ValidString(elem) {
				panic(fmt.Sprintf("%s[%d]: contains invalid UTF-8", field, i))
			}
		}
		return
	}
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
	if _, err := jcs.Canonicalize(v); err != nil {
		panic(fmt.Sprintf("%s: value is not JCS-canonicalizable: %v", field, err))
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

	doc, signedEntries, err := a.buildSignedARDManifest(base, unsigned, now)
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

func (a *App) buildSignedARDManifest(base string, entries []ARDEntry, now time.Time) (map[string]any, []ARDEntry, error) {
	didDomain := a.didWebDomain(base)
	pub := a.ardPublisherDomain(base)
	did := "did:web:" + didDomain
	signedEntries := make([]ARDEntry, 0, len(entries))
	rendered := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		tm, err := a.buildSignedPublisherManifest(e, pub, did, now)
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
	if err := a.signARDCatalogDocument(doc, base, now); err != nil {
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

func (a *App) resolvedARDEntries(base string) []ARDEntry {
	cfg := a.ard
	out := make([]ARDEntry, 0, len(cfg.Entries)+5)
	seenID := make(map[string]bool, len(cfg.Entries))
	seenURL := make(map[string]bool, len(cfg.Entries))

	var pluginURL, pluginDigest, pluginVersion string
	if a.agentPlugin != nil {
		pluginURL = base + a.agentPlugin.archivePath()
		pluginVersion = a.agentPlugin.Version
		if archive, digest, err := a.agentPluginArchive(base); err != nil {
			slog.Warn("ard: building agent plugin archive failed", "plugin", a.agentPlugin.Name, "error", err)
		} else if len(archive) > 0 {
			pluginDigest = digest
		}
	}

	for _, e := range cfg.Entries {
		c := cloneARDEntry(e)
		if c.URL != "" {
			c.URL = resolveCatalogURL(base, c.URL)
			seenURL[c.URL] = true
		}
		for i := range c.TrustManifests {
			if c.TrustManifests[i].Subject != nil && c.TrustManifests[i].Subject.URL != "" {
				c.TrustManifests[i].Subject.URL = resolveCatalogURL(base, c.TrustManifests[i].Subject.URL)
			}
		}
		if pluginURL != "" && c.URL == pluginURL {
			if c.Digest == "" && pluginDigest != "" {
				c.Digest = pluginDigest
			}
			if c.Version == "" && pluginVersion != "" {
				c.Version = pluginVersion
			}
		}
		seenID[c.Identifier] = true
		out = append(out, c)
	}
	if cfg.DisableAutoEntries {
		return out
	}

	pub := a.ardPublisherDomain(base)
	slug := a.ardAppSlug()
	addIfNew := func(e ARDEntry) {
		if seenID[e.Identifier] || (e.URL != "" && seenURL[e.URL]) {
			return
		}
		seenID[e.Identifier] = true
		if e.URL != "" {
			seenURL[e.URL] = true
		}
		out = append(out, e)
	}

	// 1. MCP Server Card (when framework.WithMCP is explicitly mounted, not dev-implied)
	if a.mcpAutoMount && !a.mcpMountDevImplied {
		cardURL := base + "/.well-known/mcp/server-card.json"
		altURL := base + "/mcp/server-card"
		if !seenURL[cardURL] && !seenURL[altURL] {
			_, version := a.MCP.ServerInfo()
			var caps []string
			if anonymous, err := a.MCP.ListToolsFor(context.Background()); err == nil {
				for _, t := range anonymous {
					if t.DevImplied() {
						continue
					}
					caps = append(caps, t.Name)
				}
				slices.Sort(caps)
			}
			addIfNew(ARDEntry{
				Identifier:   "urn:air:" + pub + ":mcp/" + slug,
				DisplayName:  a.mcpDisplayName(),
				Type:         ARDTypeMCPServerCard,
				URL:          cardURL,
				Capabilities: caps,
				Description:  a.mcpCardDescription(),
				Version:      version,
			})
		}
	}

	// 2. A2A Agent Card (when a mounted UIHost configures AgentCard)
	if name, desc, version, ok := a.uiHostAgentCardSummary(); ok {
		addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":agent/" + slug,
			DisplayName: cmp.Or(name, a.mcpDisplayName()),
			Type:        ARDTypeA2AAgentCard,
			URL:         base + "/.well-known/agent-card.json",
			Description: desc,
			Version:     version,
		})
	}

	// 3. Agent Skills (from framework.WithAgentSkills)
	for _, sk := range a.agentSkills {
		if sk.Name == "" || sk.URL == "" {
			continue
		}
		mediaType := ARDTypeAgentSkillsMD
		if sk.Type == "archive" {
			mediaType = ARDTypeAgentSkillsZip
		}
		addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":skill/" + ardSlug(sk.Name),
			DisplayName: sk.Name,
			Type:        mediaType,
			URL:         resolveCatalogURL(base, sk.URL),
			Description: sk.Description,
			Digest:      sk.Digest,
		})
	}

	// 4. Agent Plugin bundle (from framework.WithAgentPlugin)
	if a.agentPlugin != nil && pluginDigest != "" {
		addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":plugin/" + a.agentPlugin.Name,
			DisplayName: cmp.Or(a.agentPlugin.DisplayName, a.agentPlugin.Name),
			Type:        ARDTypeAgentPluginsZip,
			URL:         pluginURL,
			Description: a.agentPlugin.Description,
			Version:     pluginVersion,
			Digest:      pluginDigest,
		})
	}

	// 5. ARD Registry itself (when RegistryPath is enabled)
	if cfg.RegistryPath != "" {
		hostName := a.Config.Name
		if cfg.Host != nil && cfg.Host.DisplayName != "" {
			hostName = cfg.Host.DisplayName
		}
		addIfNew(ARDEntry{
			Identifier:  "urn:air:" + pub + ":registry/" + slug,
			DisplayName: cmp.Or(hostName, "GoFastr") + " ARD Registry",
			Type:        ARDTypeAIRegistry,
			URL:         base + cfg.RegistryPath,
			Description: "Agentic Resource Discovery (ARD) search registry.",
		})
	}

	return out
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

func renderARDEntry(e ARDEntry, includeRepQueries bool) map[string]any {
	m := make(map[string]any, 12+len(e.Extensions))
	if e.Context != nil {
		m["@context"] = e.Context
	}
	m["identifier"] = e.Identifier
	if e.DisplayName != "" {
		m["displayName"] = e.DisplayName
	}
	m["type"] = e.Type
	if e.URL != "" {
		m["url"] = e.URL
	} else if e.Data != nil {
		m["data"] = e.Data
	}
	if includeRepQueries && len(e.RepresentativeQueries) > 0 {
		m["representativeQueries"] = e.RepresentativeQueries
	}
	if len(e.Capabilities) > 0 {
		m["capabilities"] = e.Capabilities
	}
	if e.Description != "" {
		m["description"] = e.Description
	}
	if len(e.Tags) > 0 {
		m["tags"] = e.Tags
	}
	if e.Version != "" {
		m["version"] = e.Version
	}
	if e.UpdatedAt != "" {
		m["updatedAt"] = e.UpdatedAt
	}
	if e.Digest != "" {
		m["digest"] = e.Digest
	}
	if len(e.Metadata) > 0 {
		m["metadata"] = e.Metadata
	}
	if e.Publisher != nil {
		m["publisher"] = e.Publisher
	}
	if len(e.TrustManifests) > 0 {
		m["trustManifests"] = e.TrustManifests
	}
	for k, v := range e.Extensions {
		m[k] = v
	}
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
		b = []byte(`{"errorCode":"INTERNAL","message":"internal error"}`)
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
	return jsonexact.Unmarshal(body, dst)
}

func (a *App) handleARDSearch(w http.ResponseWriter, r *http.Request) {
	if a.ard == nil {
		http.NotFound(w, r)
		return
	}
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		a.writeARDError(w, r, http.StatusUnsupportedMediaType, ardErrorBody{
			ErrorCode: "UNSUPPORTED_MEDIA_TYPE",
			Message:   "Content-Type must be application/json",
		})
		return
	}
	var req ardSearchRequest
	if err := decodeARDBody(w, r, &req); err != nil {
		a.writeARDDecodeError(w, r, err)
		return
	}
	if req.Query == nil || strings.TrimSpace(req.Query.Text) == "" {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "query.text is required"})
		return
	}
	if len(req.Query.Text) > maxARDQueryTextBytes {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "query.text exceeds maximum length"})
		return
	}
	fed := cmp.Or(req.Federation, "auto")
	switch fed {
	case "auto", "referrals", "none":
	default:
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "federation must be one of auto, referrals, none"})
		return
	}
	pageSize := 10
	if req.PageSize != nil {
		if *req.PageSize < 1 || *req.PageSize > 100 {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "pageSize must be between 1 and 100"})
			return
		}
		pageSize = *req.PageSize
	}
	offset, err := parseARDPageToken(req.PageToken)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "invalid pageToken"})
		return
	}
	queryPrefixes, err := extractARDContextPrefixes(req.Query.Context)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
		return
	}
	filters, err := parseARDFilters(req.Query.Filter)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
		return
	}

	base := a.resolveWellKnownBase(r)
	entries, err := a.ardEntriesForRegistry(base)
	if err != nil {
		a.writeARDError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "failed to prepare catalog entries"})
		return
	}
	// ARD v1.0 §5.3.2: apply filters BEFORE selecting the latest version per
	// identifier so filtering returns the newest version that satisfies filter.
	filtered, err := applyARDFilters(entries, filters, queryPrefixes)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
		return
	}
	if !hasARDVersionFilter(filters) {
		filtered = selectLatestARDVersions(filtered)
	}

	type scoredEntry struct {
		entry ARDEntry
		score int
	}
	var scored []scoredEntry
	for _, e := range filtered {
		if sc := scoreARDEntry(e, req.Query.Text); sc > 0 {
			scored = append(scored, scoredEntry{entry: e, score: sc})
		}
	}
	slices.SortStableFunc(scored, func(x, y scoredEntry) int {
		if c := cmp.Compare(y.score, x.score); c != 0 {
			return c
		}
		return cmp.Compare(x.entry.Identifier, y.entry.Identifier)
	})

	start := min(offset, len(scored))
	end := min(start+pageSize, len(scored))
	sourceURL := base + a.ard.RegistryPath
	results := make([]map[string]any, 0, end-start)
	for _, item := range scored[start:end] {
		m := renderARDEntry(item.entry, false)
		m["score"] = item.score
		m["source"] = sourceURL
		results = append(results, m)
	}

	resp := map[string]any{"results": results}
	if fed == "referrals" && len(a.ard.Referrals) > 0 {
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
	a.writeARDJSON(w, r, resp)
}

func (a *App) handleARDExplore(w http.ResponseWriter, r *http.Request) {
	if a.ard == nil {
		http.NotFound(w, r)
		return
	}
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		a.writeARDError(w, r, http.StatusUnsupportedMediaType, ardErrorBody{
			ErrorCode: "UNSUPPORTED_MEDIA_TYPE",
			Message:   "Content-Type must be application/json",
		})
		return
	}
	var req ardExploreRequest
	if err := decodeARDBody(w, r, &req); err != nil {
		a.writeARDDecodeError(w, r, err)
		return
	}
	if req.ResultType == nil || len(req.ResultType.Facets) == 0 {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "resultType.facets is required"})
		return
	}
	if len(req.ResultType.Facets) > maxARDFacets {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "too many facets requested"})
		return
	}

	type parsedFacet struct {
		req  ardExploreFacetRequest
		segs []ardPathSegment
	}
	parsedFacets := make([]parsedFacet, 0, len(req.ResultType.Facets))
	for _, fr := range req.ResultType.Facets {
		if strings.TrimSpace(fr.Field) == "" {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "facet field is required"})
			return
		}
		if fr.Limit < 0 || fr.MinCount < 0 {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "facet limit and minCount must be non-negative"})
			return
		}
		var segs []ardPathSegment
		if strings.HasPrefix(fr.Field, "$") {
			var err error
			segs, err = parseARDPathProfile(fr.Field)
			if err != nil {
				a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
				return
			}
		}
		parsedFacets = append(parsedFacets, parsedFacet{req: fr, segs: segs})
	}

	var filters []ardFilterClause
	var queryPrefixes map[string]string
	var qText string
	if req.Query != nil {
		var err error
		if len(req.Query.Text) > maxARDQueryTextBytes {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "query.text exceeds maximum length"})
			return
		}
		queryPrefixes, err = extractARDContextPrefixes(req.Query.Context)
		if err != nil {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
			return
		}
		filters, err = parseARDFilters(req.Query.Filter)
		if err != nil {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
			return
		}
		qText = strings.TrimSpace(req.Query.Text)
	}

	base := a.resolveWellKnownBase(r)
	entries, err := a.ardEntriesForRegistry(base)
	if err != nil {
		a.writeARDError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "failed to prepare catalog entries"})
		return
	}
	entries, err = applyARDFilters(entries, filters, queryPrefixes)
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: err.Error()})
		return
	}
	if !hasARDVersionFilter(filters) {
		entries = selectLatestARDVersions(entries)
	}
	if qText != "" {
		var matched []ARDEntry
		for _, e := range entries {
			if scoreARDEntry(e, qText) > 0 {
				matched = append(matched, e)
			}
		}
		entries = matched
	}

	prepared := make([]ardPreparedEntry, len(entries))
	for i, e := range entries {
		prepared[i] = prepareARDEntry(e)
	}

	facetsOut := make(map[string]any, len(parsedFacets))
	for _, pf := range parsedFacets {
		fr := pf.req
		limit := fr.Limit
		if limit == 0 {
			limit = 20
		}
		minCount := fr.MinCount
		if minCount == 0 {
			minCount = 1
		}
		counts := map[string]int{}
		for i := range prepared {
			seenVal := map[string]bool{}
			vals := extractARDValuesPrepared(&prepared[i], fr.Field, pf.segs, queryPrefixes)
			for _, v := range vals {
				if s, ok := v.(string); ok && s != "" && !seenVal[s] {
					seenVal[s] = true
					counts[s]++
				}
			}
		}
		type bucket struct {
			Value string `json:"value"`
			Count int    `json:"count"`
		}
		var buckets []bucket
		for val, cnt := range counts {
			if cnt >= minCount {
				buckets = append(buckets, bucket{Value: val, Count: cnt})
			}
		}
		slices.SortFunc(buckets, func(x, y bucket) int {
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
			buckets = []bucket{}
		}
		facetsOut[fr.Field] = map[string]any{
			"buckets":    buckets,
			"otherCount": otherCount,
		}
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
	pageSize := 50
	if raw := r.URL.Query().Get("pageSize"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "pageSize must be an integer between 1 and 100"})
			return
		}
		pageSize = n
	}
	offset, err := parseARDPageToken(r.URL.Query().Get("pageToken"))
	if err != nil {
		a.writeARDError(w, r, http.StatusBadRequest, ardErrorBody{ErrorCode: "INVALID_ARGUMENT", Message: "invalid pageToken"})
		return
	}

	base := a.resolveWellKnownBase(r)
	entries, err := a.ardEntriesForRegistry(base)
	if err != nil {
		a.writeARDError(w, r, http.StatusInternalServerError, ardErrorBody{ErrorCode: "INTERNAL", Message: "failed to prepare catalog entries"})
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
		v := raw[k]
		if k == "" {
			return nil, errors.New("filter key cannot be empty")
		}
		var segs []ardPathSegment
		if strings.HasPrefix(k, "$") {
			var err error
			segs, err = parseARDPathProfile(k)
			if err != nil {
				return nil, err
			}
		}
		var decoded any
		if err := jsonexact.Unmarshal(v, &decoded); err != nil {
			return nil, fmt.Errorf("filter[%q] has invalid JSON value", k)
		}
		if decoded == nil {
			return nil, fmt.Errorf("filter[%q] value cannot be null", k)
		}
		if isARDFilterScalar(decoded) {
			clauses = append(clauses, ardFilterClause{key: k, segs: segs, values: []any{decoded}})
			continue
		}
		if arr, ok := decoded.([]any); ok {
			if len(arr) > maxARDFilterValues {
				return nil, fmt.Errorf("filter[%q] exceeds maximum of %d values", k, maxARDFilterValues)
			}
			for _, elem := range arr {
				if !isARDFilterScalar(elem) {
					return nil, fmt.Errorf("filter[%q] array elements must be non-null JSON scalars", k)
				}
			}
			clauses = append(clauses, ardFilterClause{key: k, segs: segs, values: arr})
			continue
		}
		return nil, fmt.Errorf("filter[%q] value must be a JSON scalar or array of JSON scalars", k)
	}
	return clauses, nil
}

func hasARDVersionFilter(clauses []ardFilterClause) bool {
	for _, c := range clauses {
		if c.key == "version" {
			return true
		}
		if len(c.segs) == 1 && !c.segs[0].wildcard && c.segs[0].name == "version" {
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
		matched := true
		for _, c := range clauses {
			if !matchesARDFilter(&pe, c, queryPrefixes) {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, e)
		}
	}
	return out, nil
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
		firstVal, ok := resolveEntryMember(pe.jsonMap, pe.prefixes, segs[0].name, queryPrefixes)
		if !ok {
			return nil
		}
		nodes := []any{firstVal}
		for _, seg := range segs[1:] {
			var next []any
			for _, n := range nodes {
				if seg.wildcard {
					switch x := n.(type) {
					case []any:
						next = append(next, x...)
					case map[string]any:
						for _, k := range slices.Sorted(maps.Keys(x)) {
							next = append(next, x[k])
						}
					}
				} else if obj, ok := n.(map[string]any); ok {
					if child, exists := obj[seg.name]; exists {
						next = append(next, child)
					}
				}
			}
			nodes = next
			if len(nodes) == 0 {
				break
			}
		}
		return nodes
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
	if !strings.Contains(term, ":") {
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
	if pfx, local, ok := strings.Cut(term, ":"); ok {
		if ns, found := prefixes[pfx]; found {
			return ns + local
		}
		return term
	}
	return "https://agenticresourcediscovery.org/ns#" + term
}

func extractARDContextPrefixes(ctx any) (map[string]string, error) {
	if ctx == nil {
		return nil, nil
	}
	out := map[string]string{}
	var walk func(any, int) error
	walk = func(v any, depth int) error {
		if depth > 8 {
			return errors.New("@context nesting too deep")
		}
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				if s, ok := x[k].(string); ok {
					if len(out) >= maxARDContextPrefixes {
						return fmt.Errorf("@context exceeds maximum of %d prefix mappings", maxARDContextPrefixes)
					}
					out[k] = s
				}
			}
		case map[string]string:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				if len(out) >= maxARDContextPrefixes {
					return fmt.Errorf("@context exceeds maximum of %d prefix mappings", maxARDContextPrefixes)
				}
				out[k] = x[k]
			}
		case []any:
			for _, elem := range x {
				if err := walk(elem, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(ctx, 0); err != nil {
		return nil, err
	}
	return out, nil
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
	if !strings.HasPrefix(path, "$") || len(path) < 2 {
		return nil, fmt.Errorf("invalid JSONPath filter %q: must start with $ and carry at least one segment", path)
	}
	rest := path[1:]
	var segs []ardPathSegment
	for len(rest) > 0 {
		if len(segs) >= maxARDPathSegments {
			return nil, fmt.Errorf("JSONPath filter %q exceeds maximum of %d segments", path, maxARDPathSegments)
		}
		switch rest[0] {
		case '.':
			if strings.HasPrefix(rest, "..") {
				return nil, fmt.Errorf("unsupported JSONPath filter %q: descendant segments are outside the ARD Filter Path Profile", path)
			}
			rest = rest[1:]
			if len(rest) == 0 {
				return nil, fmt.Errorf("invalid JSONPath filter %q: trailing dot", path)
			}
			if rest[0] == '*' {
				segs = append(segs, ardPathSegment{wildcard: true})
				rest = rest[1:]
				continue
			}
			end := 0
			for i, r := range rest {
				if i == 0 {
					if !(unicode.IsLetter(r) || r == '_') {
						return nil, fmt.Errorf("invalid JSONPath filter %q: invalid shorthand name", path)
					}
				} else if !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
					break
				}
				end = i + utf8.RuneLen(r)
			}
			if end == 0 {
				return nil, fmt.Errorf("invalid JSONPath filter %q: expected segment name", path)
			}
			segs = append(segs, ardPathSegment{name: rest[:end]})
			rest = rest[end:]
		case '[':
			rest = rest[1:]
			if strings.HasPrefix(rest, "*]") {
				segs = append(segs, ardPathSegment{wildcard: true})
				rest = rest[2:]
				continue
			}
			if len(rest) == 0 || (rest[0] != '\'' && rest[0] != '"') {
				return nil, fmt.Errorf("unsupported JSONPath filter %q: bracketed selector must be wildcard or quoted name", path)
			}
			quote := rest[0]
			rest = rest[1:]
			var sb strings.Builder
			closed := false
			for i := 0; i < len(rest); i++ {
				if rest[i] == '\\' && i+1 < len(rest) {
					i++
					sb.WriteByte(rest[i])
					continue
				}
				if rest[i] == quote {
					if i+1 >= len(rest) || rest[i+1] != ']' {
						return nil, fmt.Errorf("invalid JSONPath filter %q: expected ']'", path)
					}
					rest = rest[i+2:]
					closed = true
					break
				}
				sb.WriteByte(rest[i])
			}
			if !closed {
				return nil, fmt.Errorf("invalid JSONPath filter %q: unterminated bracketed selector", path)
			}
			segs = append(segs, ardPathSegment{name: sb.String()})
		default:
			return nil, fmt.Errorf("invalid JSONPath filter %q: unexpected character %q", path, rest[0])
		}
	}
	if len(segs) == 0 || segs[0].wildcard {
		return nil, fmt.Errorf("invalid JSONPath filter %q: first segment must be a name selector", path)
	}
	return segs, nil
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

func selectLatestARDVersions(entries []ARDEntry) []ARDEntry {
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
		out = append(out, pickLatestARDEntry(grp))
	}
	return out
}

func pickLatestARDEntry(grp []ARDEntry) ARDEntry {
	allSemver := true
	parsedSV := make([]ardSemver, len(grp))
	for i, e := range grp {
		sv, ok := parseARDSemver(e.Version)
		if !ok {
			allSemver = false
			break
		}
		parsedSV[i] = sv
	}
	if allSemver {
		best := 0
		for i := 1; i < len(grp); i++ {
			if compareARDSemver(parsedSV[i], parsedSV[best]) > 0 {
				best = i
			}
		}
		return grp[best]
	}

	allTime := true
	parsedTime := make([]time.Time, len(grp))
	for i, e := range grp {
		ts, err := parseARDRFC3339(e.UpdatedAt)
		if err != nil {
			allTime = false
			break
		}
		parsedTime[i] = ts
	}
	if allTime {
		best := 0
		for i := 1; i < len(grp); i++ {
			if parsedTime[i].After(parsedTime[best]) {
				best = i
			}
		}
		return grp[best]
	}
	return grp[0]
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

func parseARDSemver(s string) (ardSemver, bool) {
	if s == "" {
		return ardSemver{}, false
	}
	core, build, hasBuild := strings.Cut(s, "+")
	if hasBuild {
		if build == "" {
			return ardSemver{}, false
		}
		for _, id := range strings.Split(build, ".") {
			if id == "" {
				return ardSemver{}, false
			}
			for i := 0; i < len(id); i++ {
				if !isSemverIdentChar(id[i]) {
					return ardSemver{}, false
				}
			}
		}
	}
	core, pre, hasPre := strings.Cut(core, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return ardSemver{}, false
	}
	var nums [3]int
	for i, p := range parts {
		if !isASCIIDigits(p) || (len(p) > 1 && p[0] == '0') {
			return ardSemver{}, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return ardSemver{}, false
		}
		nums[i] = n
	}
	sv := ardSemver{major: nums[0], minor: nums[1], patch: nums[2]}
	if hasPre {
		if pre == "" {
			return ardSemver{}, false
		}
		sv.prerelease = strings.Split(pre, ".")
		for _, id := range sv.prerelease {
			if id == "" {
				return ardSemver{}, false
			}
			for i := 0; i < len(id); i++ {
				if !isSemverIdentChar(id[i]) {
					return ardSemver{}, false
				}
			}
			if isASCIIDigits(id) && len(id) > 1 && id[0] == '0' {
				return ardSemver{}, false
			}
		}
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

func scoreARDEntry(e ARDEntry, query string) int {
	q := asciicase.Lower(strings.TrimSpace(query))
	if q == "" {
		return 0
	}
	tokens := ardTokens(q, maxARDQueryTokens)
	if len(tokens) == 0 {
		return 0
	}
	score := 0
	for _, rq := range e.RepresentativeQueries {
		lrq := asciicase.Lower(rq)
		if lrq == q {
			return 100
		}
		if strings.Contains(lrq, q) || strings.Contains(q, lrq) {
			score = max(score, 90)
		}
		if ov := tokenOverlapScore(tokens, ardTokens(lrq, 0), 85); ov > score {
			score = ov
		}
	}
	name := asciicase.Lower(e.DisplayName)
	desc := asciicase.Lower(e.Description)
	if name != "" && strings.Contains(name, q) {
		score = max(score, 80)
	}
	if desc != "" && strings.Contains(desc, q) {
		score = max(score, 70)
	}

	var corpus []string
	corpus = append(corpus, ardTokens(name, 0)...)
	corpus = append(corpus, ardTokens(desc, 0)...)
	corpus = append(corpus, ardTokens(e.Identifier, 0)...)
	corpus = append(corpus, ardTokens(e.Type, 0)...)
	for _, c := range e.Capabilities {
		corpus = append(corpus, ardTokens(c, 0)...)
	}
	for _, t := range e.Tags {
		corpus = append(corpus, ardTokens(t, 0)...)
	}
	for _, rq := range e.RepresentativeQueries {
		corpus = append(corpus, ardTokens(rq, 0)...)
	}
	if ov := tokenOverlapScore(tokens, corpus, 75); ov > score {
		score = ov
	}
	if score > 100 {
		score = 100
	}
	return score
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
		if docSet[qt] {
			hits++
			continue
		}
		if len(qt) < 3 {
			continue
		}
		for dt := range docSet {
			if len(dt) >= 3 && (strings.HasPrefix(dt, qt) || strings.HasPrefix(qt, dt)) {
				hits++
				break
			}
		}
	}
	if hits == 0 {
		return 0
	}
	sc := (hits * ceiling) / len(queryTokens)
	if sc == 0 {
		sc = 1
	}
	return sc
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
