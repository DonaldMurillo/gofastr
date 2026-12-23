package middleware

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

// requestIsHTTPS reports whether r came over TLS, via a trusted proxy sending
// X-Forwarded-Proto: https (ASCII case-insensitive), or force is set.
// When trusted is empty, it falls back to clientip.TrustedFrom(r.Context()).
func requestIsHTTPS(r *http.Request, force bool, trusted clientip.Proxies) bool {
	if force {
		return true
	}
	if trusted.Empty() {
		trusted = clientip.TrustedFrom(r.Context())
	}
	return clientip.IsHTTPS(r, trusted)
}

// SecurityHeadersConfig controls defensive HTTP response headers.
type SecurityHeadersConfig struct {
	ContentSecurityPolicy string
	ReferrerPolicy        string
	FrameOptions          string
	PermissionsPolicy     string

	// CrossOriginResourcePolicy defaults to "same-origin"; "cross-origin" opts out.
	CrossOriginResourcePolicy string

	// CrossOriginOpenerPolicy defaults to "same-origin"; "unsafe-none" opts out.
	CrossOriginOpenerPolicy string

	// HSTSMaxAge is the Strict-Transport-Security max-age: zero means one year, -1 disables the header.
	HSTSMaxAge     int
	HSTSIncludeSub bool
	HSTSPreload    bool

	// Secure sends HSTS on plain HTTP too; false keeps auto-detection (direct TLS or X-Forwarded-Proto: https from a trusted proxy), and HSTSMaxAge: -1 is the off switch.
	Secure bool

	// TrustedProxies lists peer IPs or CIDRs whose X-Forwarded-Proto: https
	// header is honored; when empty, falls back to AppConfig.TrustedProxies on
	// the request context (clientip.TrustedFrom) and trusts no proxy when
	// neither is configured.
	TrustedProxies []string

	// CSPReportURI, when set, is where browsers send policy violation reports: it is named
	// CSPReportEndpoint in Reporting-Endpoints (beside any endpoints already set), each policy
	// that names neither report-to nor report-uri gains both, and the default policy gains
	// 'report-sample'.
	CSPReportURI string

	// TrustedTypesPolicies names more Trusted Types policies the default policy lets page
	// scripts create, beside TrustedTypesPolicy; "default" names the browser's catch-all one.
	TrustedTypesPolicies []string

	// NoTrustedTypes drops require-trusted-types-for and trusted-types from the default policy.
	NoTrustedTypes bool

	// MediaSources names more sources the default policy lets audio and video load from, beside
	// 'self'. Setting it beside ContentSecurityPolicy panics.
	MediaSources []string

	// ConnectSources names more sources the default policy lets fetch, XHR, EventSource and
	// WebSocket connect to, beside 'self'. Setting it beside ContentSecurityPolicy panics.
	ConnectSources []string
}

// TrustedTypesPolicy is the Trusted Types policy the runtime creates; the default policy
// requires one for every HTML and script sink and allows only this name and TrustedTypesPolicies.
const TrustedTypesPolicy = "gofastr"

type resolvedSecurityHeaders struct {
	csp                string
	previewCSP         string
	reportingEndpoints string
	referrer           string
	frameOptions       string
	permissions        string
	corp               string
	coop               string
	hstsValue          string
	secure             bool
	trusted            clientip.Proxies
}

func resolveSecurityHeaders(cfg SecurityHeadersConfig) resolvedSecurityHeaders {
	reportURI := strings.TrimSpace(cfg.CSPReportURI)
	if reportURI != "" && !bareCSPValue(reportURI) {
		panic("middleware: SecurityHeadersConfig.CSPReportURI " + strconv.Quote(reportURI) +
			" is not a bare URL: it may not hold a space, quote, comma, semicolon, backslash or control byte")
	}
	csp, previewCSP := cfg.ContentSecurityPolicy, ""
	if csp != "" && len(cfg.MediaSources) > 0 {
		panic("middleware: SecurityHeadersConfig.MediaSources has no effect beside ContentSecurityPolicy: " +
			"add the media-src directive to ContentSecurityPolicy or drop it to use the default policy")
	}
	if csp != "" && len(cfg.ConnectSources) > 0 {
		panic("middleware: SecurityHeadersConfig.ConnectSources has no effect beside ContentSecurityPolicy: " +
			"add the connect-src directive to ContentSecurityPolicy or drop it to use the default policy")
	}
	if csp == "" {
		csp = defaultCSP(reportURI, true, "", cfg.MediaSources, cfg.ConnectSources)
		if !cfg.NoTrustedTypes {
			csp = defaultCSP(reportURI, false, TrustedTypesDirectives(cfg.TrustedTypesPolicies...), cfg.MediaSources, cfg.ConnectSources)
			previewCSP = defaultCSP(reportURI, false, previewTrustedTypes, cfg.MediaSources, cfg.ConnectSources)
		}
	}
	reportingEndpoints := ""
	if reportURI != "" {
		csp = withCSPReporting(csp, reportURI)
		if previewCSP != "" {
			previewCSP = withCSPReporting(previewCSP, reportURI)
		}
		reportingEndpoints = CSPReportEndpoint + `="` + reportURI + `"`
	}
	return resolvedSecurityHeaders{
		csp:                csp,
		previewCSP:         previewCSP,
		reportingEndpoints: reportingEndpoints,
		referrer:           defaultString(cfg.ReferrerPolicy, "no-referrer"),
		frameOptions:       defaultString(cfg.FrameOptions, "DENY"),
		permissions:        defaultString(cfg.PermissionsPolicy, "geolocation=(), microphone=(), camera=()"),
		corp:               defaultString(cfg.CrossOriginResourcePolicy, "same-origin"),
		coop:               defaultString(cfg.CrossOriginOpenerPolicy, "same-origin"),
		hstsValue:          buildHSTSHeader(cfg.HSTSMaxAge, cfg.HSTSIncludeSub, cfg.HSTSPreload),
		secure:             cfg.Secure,
		trusted:            clientip.MustParseProxies("middleware: SecurityHeadersConfig.TrustedProxies", cfg.TrustedProxies),
	}
}

func defaultString(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

func defaultCSP(reportURI string, noTrustedTypes bool, trustedTypes string, mediaSources, connectSources []string) string {
	src := "'self'"
	if reportURI != "" {
		src += " 'report-sample'"
	}
	csp := "default-src " + src + "; img-src 'self' data:; object-src 'none'; worker-src 'self'; " +
		"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	if media := MediaSrcDirective(mediaSources...); media != "" {
		csp += "; " + media
	}
	if connect := ConnectSrcDirective(connectSources...); connect != "" {
		csp += "; " + connect
	}
	if !noTrustedTypes {
		csp += "; " + trustedTypes
	}
	return csp
}

func buildHSTSHeader(maxAge int, includeSub, preload bool) string {
	if maxAge == 0 {
		maxAge = 31536000
	}
	if maxAge <= 0 {
		return ""
	}
	val := "max-age=" + strconv.Itoa(maxAge)
	if includeSub {
		val += "; includeSubDomains"
	}
	if preload {
		val += "; preload"
	}
	return val
}

// SecurityHeaders sets CSP, nosniff, referrer, frame, permissions, CORP, COOP and HTTPS-only HSTS headers, each with a strict default.
func SecurityHeaders(cfg SecurityHeadersConfig) Middleware {
	sh := resolveSecurityHeaders(cfg)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			if sh.previewCSP != "" && isLinkPreviewFetcher(r.UserAgent()) {
				h.Set("Content-Security-Policy", sh.previewCSP)
				h.Add("Vary", "User-Agent")
			} else {
				h.Set("Content-Security-Policy", sh.csp)
			}
			if sh.reportingEndpoints != "" {
				addReportingEndpoint(h, sh.reportingEndpoints)
			}
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", sh.referrer)
			h.Set("X-Frame-Options", sh.frameOptions)
			h.Set("Permissions-Policy", sh.permissions)
			h.Set("Cross-Origin-Resource-Policy", sh.corp)
			h.Set("Cross-Origin-Opener-Policy", sh.coop)
			h.Set("X-XSS-Protection", "0")
			if sh.hstsValue != "" && requestIsHTTPS(r, sh.secure, sh.trusted) {
				h.Set("Strict-Transport-Security", sh.hstsValue)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// previewTrustedTypes: headers/preview-fetchers-get-a-looser-name-list.
const previewTrustedTypes = "require-trusted-types-for 'script'; trusted-types * 'allow-duplicates'"

func isLinkPreviewFetcher(ua string) bool {
	return strings.Contains(ua, "facebookexternalhit/") || strings.Contains(ua, "Twitterbot/")
}

// MediaSrcDirective returns media-src 'self' then each source once, "" for none, and panics on a malformed source.
func MediaSrcDirective(sources ...string) string {
	return srcDirective("media-src", "media source", sources)
}

// ConnectSrcDirective returns connect-src 'self' then each source once, "" for none, and panics on a malformed source.
func ConnectSrcDirective(sources ...string) string {
	return srcDirective("connect-src", "connect source", sources)
}

func srcDirective(directive, kind string, sources []string) string {
	if len(sources) == 0 {
		return ""
	}
	list := []string{"'self'"}
	for _, s := range sources {
		if s == "" || !bareCSPValue(s) {
			panic("middleware: " + kind + " " + strconv.Quote(s) +
				" is not a bare CSP source: it may not be blank or hold a space, quote, comma, semicolon, backslash or control byte")
		}
		if !slices.Contains(list, s) {
			list = append(list, s)
		}
	}
	return directive + " " + strings.Join(list, " ")
}

func bareCSPValue(u string) bool {
	for i := 0; i < len(u); i++ {
		switch c := u[i]; {
		case c <= ' ' || c == 0x7f, c == '"', c == '\'', c == ',', c == ';', c == '\\':
			return false
		}
	}
	return true
}

func withCSPReporting(csp, uri string) string {
	parts := strings.Split(csp, ",")
	for i, part := range parts {
		hasTo, hasURI := false, false
		for _, d := range strings.Split(part, ";") {
			f := strings.Fields(d)
			if len(f) == 0 {
				continue
			}
			switch strings.ToLower(f[0]) {
			case "report-to":
				hasTo = true
			case "report-uri":
				hasURI = true
			}
		}
		if hasTo || hasURI {
			parts[i] = strings.TrimSpace(part)
			continue
		}
		parts[i] = strings.TrimRight(strings.TrimSpace(part), "; ") + "; report-to " + CSPReportEndpoint + "; report-uri " + uri
	}
	return strings.Join(parts, ", ")
}

func addReportingEndpoint(h http.Header, endpoint string) {
	const header = "Reporting-Endpoints"
	values := h.Values(header)
	lines := slices.DeleteFunc(values, func(line string) bool {
		return strings.TrimSpace(line) == ""
	})
	if len(lines) != len(values) {
		h[header] = lines
	}
	for _, line := range lines {
		for _, member := range splitOutsideQuotes(line) {
			name, _, _ := strings.Cut(strings.TrimSpace(member), "=")
			if strings.TrimSpace(name) == CSPReportEndpoint {
				return
			}
		}
	}
	if len(lines) == 1 {
		if existing := strings.TrimSpace(lines[0]); existing != "" {
			endpoint = existing + ", " + endpoint
		}
		h.Set(header, endpoint)
		return
	}
	h.Add(header, endpoint)
}

// splitOutsideQuotes splits a structured-field dictionary at the commas
// that sit outside its quoted strings, honouring backslash escapes in them.
func splitOutsideQuotes(s string) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case !quoted && c == ',':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// TrustedTypesDirectives returns the default policy's Trusted Types directives,
// require-trusted-types-for 'script' and trusted-types naming TrustedTypesPolicy and
// extra; it panics on a name the trusted-types grammar refuses or on 'none'.
func TrustedTypesDirectives(extra ...string) string {
	names := []string{TrustedTypesPolicy}
	for _, n := range extra {
		if !validTrustedTypesName(n) {
			panic("middleware: Trusted Types policy name " + strconv.Quote(n) +
				" is not a policy name: use letters, digits and - # = _ / @ . %")
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return "require-trusted-types-for 'script'; trusted-types " + strings.Join(names, " ")
}

func validTrustedTypesName(n string) bool {
	if n == "" {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-#=_/@.%", c) >= 0) {
			return false
		}
	}
	return true
}
