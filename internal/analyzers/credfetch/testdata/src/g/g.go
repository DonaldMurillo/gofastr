// Package g holds credfetch shapes the other fixtures leave out.
package g

import (
	"net/http"
	"net/url"
	"strings"
)

func noRedirect(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }

func codeRequest() *http.Request {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	return req
}

// twice: one client, two credential fetches, one report.
var twice = &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`

func fetchTwice() {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	twice.Do(req)
	req2, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	twice.Do(req2)
}

// guardedCopy: the copy's CheckRedirect is set before its address is
// taken.
func guardedCopy() {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	cp := http.Client{Timeout: 1}
	cp.CheckRedirect = noRedirect
	client := &cp
	client.Do(req)
}

type provider struct{ httpClient *http.Client }

// bothWriters: a field assigned an unguarded and then a guarded client
// stays quiet.
func (p *provider) reset() { p.httpClient = &http.Client{} }

func newGuarded() *provider {
	return &provider{httpClient: &http.Client{CheckRedirect: noRedirect}}
}

func (p *provider) fetch() {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	p.httpClient.Do(req)
}

// testOnly is used only from a test file: quiet.
var testOnly = &http.Client{}

// nilPolicy: a nil CheckRedirect is Go's default policy.
func nilPolicy() {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	c := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	c.CheckRedirect = nil
	c.Do(req)
}


// nilFactory: a client-returning function that sets a nil policy guards
// nothing.
func nilFactory() *http.Client {
	c := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	c.CheckRedirect = nil
	return c
}

func useNilFactory() {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	nilFactory().Do(req)
}
