package framework

import (
	"cmp"
	"encoding/xml"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// Really Simple Licensing (RSL 1.0) constants (https://rslstandard.org/rsl).
const (
	RSLNamespace   = "https://rslstandard.org/rsl"
	RSLMediaType   = "application/rsl+xml"
	RSLDefaultPath = "/license.xml"
)

// RSLConfig configures an RSL 1.0 XML license document served at Path (default
// "/license.xml") and wired into UIHost's Link header, HTML <link rel="license">,
// and /robots.txt License: directive.
type RSLConfig struct {
	// Path is the served URL path; empty defaults to "/license.xml".
	Path string
	// MaxAgeDays is the optional positive max-age attribute (days) on <rsl>.
	MaxAgeDays int
	// Contents lists at least one licensed digital asset scope (<content>).
	Contents []RSLContent
}

// RSLContent defines licensing terms for one asset or path prefix (<content>).
type RSLContent struct {
	// URL is the required path or canonical URL (e.g. "/" or "/docs/").
	URL string
	// Server is an optional RSL Open License Protocol (OLP) server URL.
	Server string
	// LastMod is an optional RFC 3339 timestamp with a UTC offset.
	LastMod string
	// Licenses lists at least one <license> element for this scope.
	Licenses []RSLLicense
	// Copyright is an optional rights holder statement (<copyright>).
	Copyright string
	// Terms is an optional URL to supplemental legal terms (<terms>).
	Terms string
}

// RSLLicense defines permitted/prohibited uses and compensation terms (<license>).
type RSLLicense struct {
	PermitsUsage   []string // RSL §3.4.1.1: all, ai-all, ai-train, ai-input, ai-index, search
	PermitsUser    []string // RSL §3.4.1.2: commercial, non-commercial, education, government, personal
	PermitsGeo     []string // ISO 3166-1 alpha-2 codes (e.g. "US", "DE")
	ProhibitsUsage []string
	ProhibitsUser  []string
	ProhibitsGeo   []string
	Payment        *RSLPayment
}

// RSLPayment defines compensation requirements (<payment>, RSL §3.7).
type RSLPayment struct {
	// Type is optional unless Amount is set: purchase, subscription, training,
	// crawl, use, contribution, attribution, or free.
	Type     string
	Standard string // shared license identifier URL (<standard>)
	Custom   string // publisher licensing process URL (<custom>)
	Amount   string // explicit non-negative decimal monetary cost (<amount>)
	Currency string // uppercase ISO 4217 code required when Amount is set (e.g. "USD")
}

var (
	rslUsageTokens = map[string]bool{
		"all": true, "ai-all": true, "ai-train": true, "ai-input": true, "ai-index": true, "search": true,
	}
	rslUserTokens = map[string]bool{
		"commercial": true, "non-commercial": true, "education": true, "government": true, "personal": true,
	}
	rslPaymentTypes = map[string]bool{
		"purchase": true, "subscription": true, "training": true, "crawl": true,
		"use": true, "contribution": true, "attribution": true, "free": true,
	}
)

// WithRSL serves a Really Simple Licensing (RSL 1.0) XML document at cfg.Path
// (default "/license.xml") with Content-Type application/rsl+xml; charset=utf-8
// and wires rel="license" discovery links and robots.txt License: on mounted
// UIHosts. Invalid configurations panic at option construction time.
func WithRSL(cfg RSLConfig) AppOption {
	cloned := cloneRSLConfig(cfg)
	validateRSLConfig(&cloned)
	return func(a *App) { a.rsl = &cloned }
}

func (c *RSLConfig) routePath() string {
	return cmp.Or(c.Path, RSLDefaultPath)
}

func cloneRSLConfig(cfg RSLConfig) RSLConfig {
	out := RSLConfig{
		Path:       strings.TrimSpace(cfg.Path),
		MaxAgeDays: cfg.MaxAgeDays,
	}
	if cfg.Contents != nil {
		out.Contents = make([]RSLContent, len(cfg.Contents))
		for i, c := range cfg.Contents {
			cc := c
			if c.Licenses != nil {
				cc.Licenses = make([]RSLLicense, len(c.Licenses))
				for j, l := range c.Licenses {
					lc := l
					lc.PermitsUsage = slices.Clone(l.PermitsUsage)
					lc.PermitsUser = slices.Clone(l.PermitsUser)
					lc.PermitsGeo = slices.Clone(l.PermitsGeo)
					lc.ProhibitsUsage = slices.Clone(l.ProhibitsUsage)
					lc.ProhibitsUser = slices.Clone(l.ProhibitsUser)
					lc.ProhibitsGeo = slices.Clone(l.ProhibitsGeo)
					if l.Payment != nil {
						p := *l.Payment
						lc.Payment = &p
					}
					cc.Licenses[j] = lc
				}
			}
			out.Contents[i] = cc
		}
	}
	return out
}

func isValidISO4217(code string) bool {
	return len(code) == 3 &&
		code[0] >= 'A' && code[0] <= 'Z' &&
		code[1] >= 'A' && code[1] <= 'Z' &&
		code[2] >= 'A' && code[2] <= 'Z'
}

func isValidRSLDecimal(s string) bool {
	if s == "" {
		return false
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if !isASCIIDigits(intPart) {
		return false
	}
	if hasDot && !isASCIIDigits(fracPart) {
		return false
	}
	return true
}

func validateRSLConfig(cfg *RSLConfig) {
	validateWellKnownRoutePath("framework.WithRSL", "Path", cfg.Path)
	if cfg.MaxAgeDays < 0 {
		panic("framework.WithRSL: MaxAgeDays must be non-negative")
	}
	if len(cfg.Contents) == 0 {
		panic("framework.WithRSL: at least one Content entry is required")
	}
	for i, c := range cfg.Contents {
		validateRSLContent(i, c)
	}
}

func validateRSLContent(i int, c RSLContent) {
	if strings.TrimSpace(c.URL) == "" {
		panic(fmt.Sprintf("framework.WithRSL: Contents[%d].URL is required", i))
	}
	validateWellKnownURL("framework.WithRSL", fmt.Sprintf("Contents[%d].URL", i), c.URL)
	validateWellKnownURL("framework.WithRSL", fmt.Sprintf("Contents[%d].Server", i), c.Server)
	validateWellKnownURL("framework.WithRSL", fmt.Sprintf("Contents[%d].Terms", i), c.Terms)
	if c.LastMod != "" {
		if _, err := parseARDRFC3339(c.LastMod); err != nil {
			panic(fmt.Sprintf("framework.WithRSL: Contents[%d].LastMod must be RFC 3339 with UTC offset", i))
		}
	}
	if len(c.Licenses) == 0 {
		panic(fmt.Sprintf("framework.WithRSL: Contents[%d]: at least one License is required", i))
	}
	for j, l := range c.Licenses {
		validateRSLLicense(i, j, l)
	}
}

func validateRSLLicense(i, j int, l RSLLicense) {
	lp := fmt.Sprintf("framework.WithRSL: Contents[%d].Licenses[%d]", i, j)
	validateRSLTokens(lp+".PermitsUsage", l.PermitsUsage, rslUsageTokens)
	validateRSLTokens(lp+".ProhibitsUsage", l.ProhibitsUsage, rslUsageTokens)
	validateRSLTokens(lp+".PermitsUser", l.PermitsUser, rslUserTokens)
	validateRSLTokens(lp+".ProhibitsUser", l.ProhibitsUser, rslUserTokens)
	validateRSLGeo(lp+".PermitsGeo", l.PermitsGeo)
	validateRSLGeo(lp+".ProhibitsGeo", l.ProhibitsGeo)
	if l.Payment != nil {
		validateRSLPayment(i, j, lp, l.Payment)
	}
}

func validateRSLPayment(i, j int, lp string, p *RSLPayment) {
	if p.Type != "" && !rslPaymentTypes[p.Type] {
		panic(fmt.Sprintf("%s.Payment.Type %q is invalid", lp, p.Type))
	}
	if p.Amount != "" {
		if p.Type == "" {
			panic(lp + ".Payment.Type is required when Amount is set")
		}
		if !isValidRSLDecimal(p.Amount) {
			panic(lp + ".Payment.Amount must be a non-negative decimal number (digits with optional fractional digits)")
		}
		if !isValidISO4217(p.Currency) {
			panic(lp + ".Payment.Currency must be an uppercase 3-letter ISO 4217 code when Amount is set")
		}
	} else if p.Currency != "" {
		panic(lp + ".Payment.Currency requires Amount to be set")
	}
	validateWellKnownURL("framework.WithRSL", fmt.Sprintf("Contents[%d].Licenses[%d].Payment.Standard", i, j), p.Standard)
	validateWellKnownURL("framework.WithRSL", fmt.Sprintf("Contents[%d].Licenses[%d].Payment.Custom", i, j), p.Custom)
}

func validateRSLTokens(field string, tokens []string, allowed map[string]bool) {
	for _, tok := range tokens {
		if !allowed[tok] {
			panic(fmt.Sprintf("%s: unsupported RSL token %q", field, tok))
		}
	}
}

func validateRSLGeo(field string, codes []string) {
	for _, code := range codes {
		if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
			panic(fmt.Sprintf("%s: %q must be an uppercase ISO 3166-1 alpha-2 country code", field, code))
		}
	}
}

func (a *App) mountRSL() {
	if a.rsl == nil || a.rslMounted {
		return
	}
	p := a.rsl.routePath()
	a.rslMounted = true
	a.router.Get(p, http.HandlerFunc(a.handleRSL))
	for _, mountable := range a.mountables {
		if discovery, ok := mountable.(interface{ SetRSLPath(string) }); ok {
			discovery.SetRSLPath(p)
		}
	}
}

type xmlRSLDoc struct {
	XMLName  xml.Name        `xml:"rsl"`
	XMLNS    string          `xml:"xmlns,attr"`
	MaxAge   int             `xml:"max-age,attr,omitempty"`
	Contents []xmlRSLContent `xml:"content"`
}

type xmlRSLContent struct {
	URL       string          `xml:"url,attr"`
	Server    string          `xml:"server,attr,omitempty"`
	LastMod   string          `xml:"lastmod,attr,omitempty"`
	Licenses  []xmlRSLLicense `xml:"license"`
	Copyright string          `xml:"copyright,omitempty"`
	Terms     string          `xml:"terms,omitempty"`
}

type xmlRSLLicense struct {
	Permits   []xmlRSLRule   `xml:"permits,omitempty"`
	Prohibits []xmlRSLRule   `xml:"prohibits,omitempty"`
	Payment   *xmlRSLPayment `xml:"payment,omitempty"`
}

type xmlRSLRule struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type xmlRSLPayment struct {
	Type     string        `xml:"type,attr,omitempty"`
	Standard string        `xml:"standard,omitempty"`
	Custom   string        `xml:"custom,omitempty"`
	Amount   *xmlRSLAmount `xml:"amount,omitempty"`
}

type xmlRSLAmount struct {
	Currency string `xml:"currency,attr"`
	Value    string `xml:",chardata"`
}

func appendRSLRule(rules []xmlRSLRule, typ string, vals []string) []xmlRSLRule {
	if len(vals) == 0 {
		return rules
	}
	return append(rules, xmlRSLRule{Type: typ, Value: strings.Join(vals, " ")})
}

func buildXMLRSLPayment(base string, p *RSLPayment) *xmlRSLPayment {
	if p == nil {
		return nil
	}
	xp := &xmlRSLPayment{Type: p.Type}
	if p.Standard != "" {
		xp.Standard = resolveCatalogURL(base, p.Standard)
	}
	if p.Custom != "" {
		xp.Custom = resolveCatalogURL(base, p.Custom)
	}
	if p.Amount != "" {
		xp.Amount = &xmlRSLAmount{Currency: p.Currency, Value: p.Amount}
	}
	return xp
}

func buildXMLRSLLicense(base string, l RSLLicense) xmlRSLLicense {
	var xl xmlRSLLicense
	xl.Permits = appendRSLRule(xl.Permits, "usage", l.PermitsUsage)
	xl.Permits = appendRSLRule(xl.Permits, "user", l.PermitsUser)
	xl.Permits = appendRSLRule(xl.Permits, "geo", l.PermitsGeo)
	xl.Prohibits = appendRSLRule(xl.Prohibits, "usage", l.ProhibitsUsage)
	xl.Prohibits = appendRSLRule(xl.Prohibits, "user", l.ProhibitsUser)
	xl.Prohibits = appendRSLRule(xl.Prohibits, "geo", l.ProhibitsGeo)
	xl.Payment = buildXMLRSLPayment(base, l.Payment)
	return xl
}

func resolveRSLContentURL(base, raw string) string {
	if !strings.HasPrefix(raw, "/") || base == "" {
		return raw
	}
	u, err := url.Parse(base)
	if err != nil {
		return raw
	}
	if p := strings.TrimRight(u.Path, "/"); p != "" {
		return p + raw
	}
	return raw
}

func buildXMLRSLContent(base string, c RSLContent) xmlRSLContent {
	xc := xmlRSLContent{
		URL:       resolveRSLContentURL(base, c.URL),
		LastMod:   c.LastMod,
		Copyright: c.Copyright,
		Licenses:  make([]xmlRSLLicense, 0, len(c.Licenses)),
	}
	if c.Server != "" {
		xc.Server = resolveCatalogURL(base, c.Server)
	}
	if c.Terms != "" {
		xc.Terms = resolveCatalogURL(base, c.Terms)
	}
	for _, l := range c.Licenses {
		xc.Licenses = append(xc.Licenses, buildXMLRSLLicense(base, l))
	}
	return xc
}

func (a *App) renderRSLXML(base string) ([]byte, error) {
	cfg := a.rsl
	doc := xmlRSLDoc{
		XMLNS:    RSLNamespace,
		MaxAge:   cfg.MaxAgeDays,
		Contents: make([]xmlRSLContent, 0, len(cfg.Contents)),
	}
	for _, c := range cfg.Contents {
		doc.Contents = append(doc.Contents, buildXMLRSLContent(base, c))
	}
	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(append([]byte(xml.Header), body...), '\n'), nil
}

func (a *App) handleRSL(w http.ResponseWriter, r *http.Request) {
	if a.rsl == nil {
		http.NotFound(w, r)
		return
	}
	body, err := a.renderRSLXML(a.resolveWellKnownBase(r))
	if err != nil {
		slog.Warn("rsl: encode license document", "error", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	a.varyWellKnown(w)
	w.Header().Set("Content-Type", RSLMediaType+"; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}
