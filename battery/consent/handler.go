package consent

import (
	"context"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

const maxBodyBytes = 16 << 10

// Init implements framework.Battery.
func (b *Battery) Init(app *framework.App) error {
	app.Router().Post(Path, handler.RefuseCrossSite(http.HandlerFunc(b.serveChoice)))
	for _, s := range b.cfg.Scripts {
		app.Router().Get(s.path(), uihost.ScriptHandler(s.JS))
	}
	return nil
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
	if from := r.PostForm.Get("from"); r.PostForm.Get("choice") == "save" && from != "" && from != b.Choice(r).encode() {
		http.Redirect(w, r, textsafe.ScrubControlBytes(savedPath(ret, savedStale)), http.StatusSeeOther)
		return
	}
	c := Choice{Made: true, Policy: b.cfg.PolicyVersion, Granted: granted, At: time.Now()}
	b.setCookie(w, r, c)
	http.Redirect(w, r, textsafe.ScrubControlBytes(ret), http.StatusSeeOther)
	if b.cfg.OnChoice != nil {
		_ = http.NewResponseController(w).Flush()
		b.cfg.OnChoice(context.WithoutCancel(r.Context()), c)
	}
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
