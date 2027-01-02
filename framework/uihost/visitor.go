package uihost

import (
	_ "embed"
	"encoding/json"
	stdhtml "html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
)

const (
	visitorPath       = "/__gofastr/visitor"
	visitorScriptPath = "/__gofastr/visitor.js"
)

var (
	formTagRe      = regexp.MustCompile(`(?i)<form\b`)
	postFormAttrRe = regexp.MustCompile(`(?i)\b(?:form)?method\s*=\s*(?:"post"|'post'|post\b)`)
)

// hasNativePostForm reports whether any HTML fragment contains a form and a
// POST method or formmethod attribute, so shared LazyNever pages keep CSRF.
func hasNativePostForm(fragments ...string) bool {
	hasForm, hasPost := false, false
	for _, s := range fragments {
		if s == "" {
			continue
		}
		hasForm = hasForm || formTagRe.MatchString(s)
		hasPost = hasPost || postFormAttrRe.MatchString(s)
		if hasForm && hasPost {
			return true
		}
	}
	return false
}

//go:embed visitor.js
var visitorSource string

var visitorScript = sync.OnceValue(func() string { return minify.ServedJS(visitorSource) })

// writeVisitorChrome puts on a shared page what a page of the visitor's own carries in its head: an
// empty stream address, and the script that fetches it with the session and the CSRF token.
func (ds *UIHost) writeVisitorChrome(parts chromeParts, extra string) {
	var needs []string
	if !ds.noLiveChannel {
		parts.headMeta.WriteString(`<meta name="gofastr-sse" content="">` + "\n")
		if slices.Contains(mergeNeededModules(parts.page, extra), "sse") {
			needs = append(needs, "stream")
		}
	}
	var widgets string
	if catalog, ok := widget.GlobalCatalog(); ok {
		needs = append(needs, "no-widgets")
		widgets = ` data-cui-visitor-widgets="` + stdhtml.EscapeString(catalog) + `"`
	}
	parts.headTail.WriteString(`<script defer src="` + ScriptURL(visitorScriptPath, []byte(visitorScript())) +
		`" data-cui-visitor="` + strings.Join(needs, " ") + `"` + widgets + `></script>` + "\n")
}

// writeVisitorCSRFOnly emits visitor.js without stream or widget discovery
// attributes so a shared LazyNever page with a native POST form still gets a
// CSRF token on submit without eagerly fetching /__gofastr/visitor on load.
func (ds *UIHost) writeVisitorCSRFOnly(parts chromeParts) {
	parts.headTail.WriteString(`<script defer src="` + ScriptURL(visitorScriptPath, []byte(visitorScript())) +
		`" data-cui-visitor=""></script>` + "\n")
}

type visitorAnswer struct {
	SSE  string `json:"sse,omitempty"`
	CSRF string `json:"csrf,omitempty"`
}

// handleVisitor gives a shared page the parts of a document that belong to one visitor.
func (ds *UIHost) handleVisitor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "Cookie")
	if rejectCrossOrigin(w, r) {
		return
	}
	if r.Header.Get(fembed.GrantHeader) != "" {
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden))
		return
	}
	id := ds.documentSession(w, r, r.Context())
	out := visitorAnswer{CSRF: middleware.MaskCSRFToken(middleware.TokenFromContext(r.Context()))}
	if id != "" && !ds.noLiveChannel {
		out.SSE = ds.streamURL(r.Context(), id, "", nil, 0)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
