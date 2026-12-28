package consent

import (
	"context"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const (
	maxBodyBytes    = 16 << 10
	onChoiceTimeout = 30 * time.Second
)

// Init implements framework.Battery.
func (b *Battery) Init(app *framework.App) error {
	app.Router().Post(Path, handler.RefuseCrossSite(http.HandlerFunc(b.serveChoice)))
	for _, s := range b.cfg.Scripts {
		app.Router().Get(s.path(), serveScript(s))
	}
	return nil
}

// serveScript refuses an address naming other content: a visitor granted the script their page named.
func serveScript(s Script) http.Handler {
	next, version := uihost.ScriptHandler(s.JS), strings.TrimPrefix(uihost.ScriptURL("", s.JS), "?v=")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != version {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (b *Battery) serveChoice(w http.ResponseWriter, r *http.Request) {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/x-www-form-urlencoded" {
		handler.WriteError(w, r, handler.Fail(http.StatusUnsupportedMediaType, i18n.StatusPhrase(http.StatusUnsupportedMediaType)))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := r.ParseForm(); err != nil {
		handler.WriteError(w, r, handler.Fail(bodylimit.FormRefusal(err)))
		return
	}
	for _, vs := range r.PostForm {
		if len(vs) > 1 {
			handler.WriteError(w, r, handler.Fail(http.StatusBadRequest, reasonBadChoice))
			return
		}
	}
	granted, ok := b.decide(r)
	if !ok {
		handler.WriteError(w, r, handler.Fail(http.StatusBadRequest, reasonBadChoice))
		return
	}
	ret := handler.SafeRelativePathOr(r.PostForm.Get("return"), "/")
	w.Header().Set("Cache-Control", "no-store")
	if b.outdated(r) {
		if r.PostForm.Get("from") != "" {
			ret = savedPath(ret, savedStale)
		}
		http.Redirect(w, r, textsafe.ScrubControlBytes(ret), http.StatusSeeOther)
		return
	}
	c := Choice{Made: true, Policy: b.cfg.PolicyVersion, Granted: granted, At: time.Now()}
	b.setCookie(w, r, c)
	b.deleteRefused(w, r, granted)
	http.Redirect(w, r, textsafe.ScrubControlBytes(ret), http.StatusSeeOther)
	if b.cfg.OnChoice != nil {
		_ = http.NewResponseController(w).Flush()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), onChoiceTimeout)
		defer cancel()
		b.cfg.OnChoice(ctx, c)
	}
}

// outdated reports a form that grants under a policy it did not show, or saves over a choice made since.
func (b *Battery) outdated(r *http.Request) bool {
	if r.PostForm.Get("policy") != b.cfg.PolicyVersion {
		return !refuses(r.PostForm)
	}
	from := r.PostForm.Get("from")
	return r.PostForm.Get("choice") == "save" && from != "" && from != b.Choice(r).encode()
}

func refuses(form url.Values) bool {
	if form.Get("choice") != "save" {
		return form.Get("choice") == "reject"
	}
	for k := range form {
		if strings.HasPrefix(k, "grant.") {
			return false
		}
	}
	return true
}

const (
	savedOK    = "1"
	savedStale = "stale"
)

func savedPath(path, state string) string {
	u, err := url.Parse(path)
	if err != nil {
		return "/"
	}
	q := u.Query()
	q.Set("saved", state)
	u.RawQuery = q.Encode()
	return u.String()
}

func (b *Battery) decide(r *http.Request) ([]string, bool) {
	choice := r.PostForm.Get("choice")
	if b.cfg.Mode == NoticeOnly {
		return nil, choice == "ack"
	}
	var granted []string
	switch choice {
	case "reject":
	case "accept":
		for _, c := range b.cfg.Categories {
			granted = append(granted, c.Name)
		}
	case "save":
		for _, c := range b.cfg.Categories {
			if r.PostForm.Get("grant."+c.Name) == "1" {
				granted = append(granted, c.Name)
			}
		}
	default:
		return nil, false
	}
	return granted, true
}
