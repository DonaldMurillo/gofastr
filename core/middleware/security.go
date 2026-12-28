package middleware

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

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
	ContentSecurityPolicy, ReferrerPolicy, FrameOptions, PermissionsPolicy string

	// CrossOriginResourcePolicy defaults to "same-origin"; "cross-origin" opts out.
	CrossOriginResourcePolicy string
	// CrossOriginOpenerPolicy defaults to "same-origin"; "unsafe-none" opts out.
	CrossOriginOpenerPolicy string
	// CSPReportURI, when set, is where browsers send policy violation reports: it is named
	// CSPReportEndpoint in Reporting-Endpoints (beside any endpoints already set), each policy
	// that names neither report-to nor report-uri gains both, and the default policy gains
	// 'report-sample'.
	CSPReportURI string

	// HSTSMaxAge is the Strict-Transport-Security max-age: zero means one year, -1 disables the header.
	HSTSMaxAge int

	HSTSIncludeSub bool
	HSTSPreload    bool
	// NoTrustedTypes drops require-trusted-types-for and trusted-types from the default policy.
	NoTrustedTypes bool

	// Secure sends HSTS on plain HTTP too; false keeps auto-detection (direct TLS or X-Forwarded-Proto: https from a trusted proxy), and HSTSMaxAge: -1 is the off switch.
	Secure bool

	// TrustedProxies lists peer IPs or CIDRs whose X-Forwarded-Proto: https
	// header is honored; when empty, falls back to AppConfig.TrustedProxies on
	// the request context (clientip.TrustedFrom) and trusts no proxy when
	// neither is configured.
	TrustedProxies []string
	// TrustedTypesPolicies names more Trusted Types policies the default policy lets page
	// scripts create, beside TrustedTypesPolicy; "default" names the browser's catch-all one.
	TrustedTypesPolicies []string
	// MediaSources names more sources the default policy lets audio and video load from, beside
	// 'self'. Setting it beside ContentSecurityPolicy panics.
	MediaSources []string
	// extra connect-src sources beside 'self'; panics beside ContentSecurityPolicy
	ConnectSources []string
}

// TrustedTypesPolicy is the Trusted Types policy the runtime creates.
const TrustedTypesPolicy = "gofastr"

// previewTrustedTypes: headers/preview-fetchers-get-a-looser-name-list.
const previewTrustedTypes = "require-trusted-types-for 'script'; trusted-types * 'allow-duplicates'"

type resolvedSecurityHeaders struct {
	csp, previewCSP, reportingEndpoints, hstsValue string
	staticHeaders                                  [7][2]string
	secure                                         bool
	trusted                                        clientip.Proxies
}

func resolveCSP(cfg SecurityHeadersConfig, reportURI string) (csp, previewCSP, reportingEndpoints string) {
	csp = cfg.ContentSecurityPolicy
	for _, c := range []struct {
		field, dir string
		vals       []string
	}{{"MediaSources", "media-src", cfg.MediaSources}, {"ConnectSources", "connect-src", cfg.ConnectSources}} {
		if csp != "" && len(c.vals) > 0 {
			panic("middleware: SecurityHeadersConfig." + c.field + " has no effect beside ContentSecurityPolicy: " +
				"add the " + c.dir + " directive to ContentSecurityPolicy or drop it to use the default policy")
		}
	}
	if csp == "" {
		if cfg.NoTrustedTypes {
			csp = defaultCSP(reportURI, "", cfg.MediaSources, cfg.ConnectSources)
		} else {
			csp = defaultCSP(reportURI, TrustedTypesDirectives(cfg.TrustedTypesPolicies...), cfg.MediaSources, cfg.ConnectSources)
			previewCSP = defaultCSP(reportURI, previewTrustedTypes, cfg.MediaSources, cfg.ConnectSources)
		}
	}
	if reportURI != "" {
		csp = withCSPReporting(csp, reportURI)
		if previewCSP != "" {
			previewCSP = withCSPReporting(previewCSP, reportURI)
		}
		reportingEndpoints = CSPReportEndpoint + `="` + reportURI + `"`
	}
	return csp, previewCSP, reportingEndpoints
}

func resolveSecurityHeaders(cfg SecurityHeadersConfig) resolvedSecurityHeaders {
	reportURI := strings.TrimSpace(cfg.CSPReportURI)
	if reportURI != "" && !bareCSPValue(reportURI) {
		panic("middleware: SecurityHeadersConfig.CSPReportURI " + strconv.Quote(reportURI) +
			" is not a bare URL: it may not hold a space, quote, comma, semicolon, backslash or control byte")
	}
	csp, previewCSP, reportingEndpoints := resolveCSP(cfg, reportURI)
	return resolvedSecurityHeaders{
		csp: csp, previewCSP: previewCSP, reportingEndpoints: reportingEndpoints,
		staticHeaders: [7][2]string{
			{"X-Content-Type-Options", "nosniff"},
			{"Referrer-Policy", cmp.Or(cfg.ReferrerPolicy, "no-referrer")},
			{"X-Frame-Options", cmp.Or(cfg.FrameOptions, "DENY")},
			{"Permissions-Policy", cmp.Or(cfg.PermissionsPolicy, "geolocation=(), microphone=(), camera=()")},
			{"Cross-Origin-Resource-Policy", cmp.Or(cfg.CrossOriginResourcePolicy, "same-origin")},
			{"Cross-Origin-Opener-Policy", cmp.Or(cfg.CrossOriginOpenerPolicy, "same-origin")},
			{"X-XSS-Protection", "0"},
		},
		hstsValue: buildHSTSHeader(cfg.HSTSMaxAge, cfg.HSTSIncludeSub, cfg.HSTSPreload),
		secure:    cfg.Secure,
		trusted:   clientip.MustParseProxies("middleware: SecurityHeadersConfig.TrustedProxies", cfg.TrustedProxies),
	}
}

func defaultCSP(reportURI, trustedTypes string, mediaSources, connectSources []string) string {
	src := "'self'"
	if reportURI != "" {
		src += " 'report-sample'"
	}
	parts := []string{"default-src " + src + "; img-src 'self' data:; object-src 'none'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"}
	for _, extra := range []string{MediaSrcDirective(mediaSources...), ConnectSrcDirective(connectSources...), trustedTypes} {
		if extra != "" {
			parts = append(parts, extra)
		}
	}
	return strings.Join(parts, "; ")
}

func buildHSTSHeader(maxAge int, includeSub, preload bool) string {
	if maxAge = cmp.Or(maxAge, 31536000); maxAge <= 0 {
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

func isLinkPreviewFetcher(ua string) bool {
	return strings.Contains(ua, "facebookexternalhit/") || strings.Contains(ua, "Twitterbot/")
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
			for _, kv := range sh.staticHeaders {
				h.Set(kv[0], kv[1])
			}
			if sh.hstsValue != "" && requestIsHTTPS(r, sh.secure, sh.trusted) {
				h.Set("Strict-Transport-Security", sh.hstsValue)
			}
			next.ServeHTTP(w, r)
		})
	}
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
	for i := range len(u) {
		if c := u[i]; c <= ' ' || c == 0x7f || strings.IndexByte(`"',;\`, c) >= 0 {
			return false
		}
	}
	return true
}

func policyHasReporting(policy string) bool {
	for d := range strings.SplitSeq(policy, ";") {
		if f := strings.Fields(d); len(f) > 0 && (strings.EqualFold(f[0], "report-to") || strings.EqualFold(f[0], "report-uri")) {
			return true
		}
	}
	return false
}

func withCSPReporting(csp, uri string) string {
	parts := strings.Split(csp, ",")
	for i, part := range parts {
		if policyHasReporting(part) {
			parts[i] = strings.TrimSpace(part)
		} else {
			parts[i] = strings.TrimRight(strings.TrimSpace(part), "; ") + "; report-to " + CSPReportEndpoint + "; report-uri " + uri
		}
	}
	return strings.Join(parts, ", ")
}

func addReportingEndpoint(h http.Header, endpoint string) {
	const header = "Reporting-Endpoints"
	values := h.Values(header)
	lines := slices.DeleteFunc(values, func(line string) bool { return strings.TrimSpace(line) == "" })
	if len(lines) != len(values) {
		h[header] = lines
	}
	for _, line := range lines {
		for _, member := range splitOutsideQuotes(line) {
			if name, _, _ := strings.Cut(strings.TrimSpace(member), "="); strings.TrimSpace(name) == CSPReportEndpoint {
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

// TrustedTypesDirectives returns require-trusted-types-for 'script' and trusted-types naming TrustedTypesPolicy and extra.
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
	for i := range len(n) {
		c := n[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-#=_/@.%", c) >= 0) {
			return false
		}
	}
	return true
}
