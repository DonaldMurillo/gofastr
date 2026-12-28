package dotimport

import (
	. "net/http"
)

func Fetch(tok string) error {
	c := &Client{} // want `http\.Client with no CheckRedirect on a credential\-bearing`
	req, err := NewRequest("GET", "https://x.example/api", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
