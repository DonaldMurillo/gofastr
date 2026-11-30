package g

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestTestOnly(t *testing.T) {
	form := url.Values{}
	form.Set("code", "c")
	req, _ := http.NewRequest(http.MethodPost, "https://stub.example/x", strings.NewReader(form.Encode()))
	testOnly.Do(req)
}
