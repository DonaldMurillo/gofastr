package aliases

import "net/http"

var a = &http.Client{} // want `http\.Client with no CheckRedirect on a credential\-bearing`
var b = a
var c = b
var d = c

func Fetch(tok string) error {
	req, err := http.NewRequest("GET", "https://x.example/api", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := d.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
