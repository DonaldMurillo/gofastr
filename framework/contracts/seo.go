package contracts

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// SEOFile holds the last complete anonymous audit. Tests and settings edits
// (including recording a deferral) do not change the app source fingerprint.
const SEOFile = ".gofastr/seo-coverage.json"

// SEOAuditVersion 4 records loopback canonicals and requires isolated anonymous visits.
const SEOAuditVersion = 4

// CoreWebVitals records a single lab visit. A nil measurement means Chrome
// provided no sample. Zero is a valid score for a stable layout.
type CoreWebVitals struct {
	LCPMillis *float64 `json:"lcpMs"`
	CLS       *float64 `json:"cls"`
	INPMillis *float64 `json:"inpMs"`
}

type SEOAudit struct {
	Version    int       `json:"version"`
	Package    string    `json:"package,omitempty"`
	Source     string    `json:"source"`
	Pages      []SEOPage `json:"pages"`
	Unexpanded int       `json:"unexpanded,omitempty"`
	Incomplete bool      `json:"incomplete,omitempty"`
}

// SEOPage stores only the checked path and results, never response bodies,
// cookies, metadata contents or browser credentials.
type SEOPage struct {
	LocalCanonical bool            `json:"localCanonical,omitempty"`
	Axe            []string        `json:"axe,omitempty"`
	Path           string          `json:"path"`
	Problem        string          `json:"problem,omitempty"`
	Excluded       bool            `json:"excluded,omitempty"`
	Checks         map[string]bool `json:"checks,omitempty"`
	Vitals         *CoreWebVitals  `json:"vitals,omitempty"`
}

var nonASCIIPath = regexp.MustCompile(`[^\x00-\x7F]+`)

// SEOPagePath validates and escapes a public page path for audits and deferrals.
func SEOPagePath(raw string) (string, error) {
	u, err := url.Parse(nonASCIIPath.ReplaceAllStringFunc(raw, url.PathEscape))
	if err != nil || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.ContainsAny(raw, "?#\\") || u.Host != "" || strings.Contains(u.Path, "\\") {
		return "", fmt.Errorf("expected a page path, got %q", raw)
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == ".." || segment == "." {
			return "", fmt.Errorf("invalid path %q", raw)
		}
	}
	return u.EscapedPath(), nil
}

// IncludesSEOFile reports whether a source can supply pages in this program.
func (p *Pass) IncludesSEOFile(rel string) bool {
	return p.SEOFiles == nil || p.SEOFiles[rel]
}

func (p *Pass) SEOSource() string {
	h := sha256.New()
	for _, f := range p.files {
		if !f.IsTest {
			body, _ := p.Source(f.Rel)
			fmt.Fprintf(h, "%d:%s%d:", len(f.Rel), f.Rel, len(body))
			h.Write(body)
		}
	}
	root, err := os.OpenRoot(p.Root)
	if err != nil {
		return ""
	}
	defer root.Close()
	for _, rel := range p.seoAssets {
		name := filepath.FromSlash(rel)
		body, err := seoAsset(root, name)
		if err != nil {
			return ""
		}
		fmt.Fprintf(h, "%d:%s%d:", len(rel), rel, len(body))
		h.Write(body)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func seoAsset(root *os.Root, name string) ([]byte, error) {
	info, err := root.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		// A link the static server cannot follow contributes only its destination.
		link, linkErr := root.Readlink(name)
		if linkErr != nil {
			return nil, linkErr
		}
		return []byte("symlink:" + link), nil
	}
	return root.ReadFile(name)
}
