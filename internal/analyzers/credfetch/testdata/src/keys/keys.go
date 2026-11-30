// Package keys pins each credential name on its own: one form key or
// header per function, so dropping any one from the lists fails.
package keys

import (
	"net/http"
	"net/url"
	"strings"
)

func formClientSecret(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("client_secret", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formPassword(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("password", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formPasswd(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("passwd", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formSecret(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("secret", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formToken(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("token", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formCode(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("code", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formApiKey(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("api_key", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formRefreshToken(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("refresh_token", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func formAccessToken(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	form := url.Values{}
	form.Set("access_token", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func headerAuthorization(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	req, _ := http.NewRequest(http.MethodGet, "https://api.example/x", nil)
	req.Header.Set("Authorization", v)
	_, _ = client.Do(req)
}

func headerProxyAuthorization(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	req, _ := http.NewRequest(http.MethodGet, "https://api.example/x", nil)
	req.Header.Set("Proxy-Authorization", v)
	_, _ = client.Do(req)
}

func headerXApiKey(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	req, _ := http.NewRequest(http.MethodGet, "https://api.example/x", nil)
	req.Header.Set("X-API-Key", v)
	_, _ = client.Do(req)
}

func headerApiKey(v string) {
	client := &http.Client{} // want `no CheckRedirect on a credential-bearing fetch`
	req, _ := http.NewRequest(http.MethodGet, "https://api.example/x", nil)
	req.Header.Set("Api-Key", v)
	_, _ = client.Do(req)
}

func formPlain(v string) {
	client := &http.Client{}
	form := url.Values{}
	form.Set("name", v)
	req, _ := http.NewRequest(http.MethodPost, "https://idp.example/x", strings.NewReader(form.Encode()))
	_, _ = client.Do(req)
}

func headerPlain(v string) {
	client := &http.Client{}
	req, _ := http.NewRequest(http.MethodGet, "https://api.example/x", nil)
	req.Header.Set("X-Request-Id", v)
	_, _ = client.Do(req)
}
