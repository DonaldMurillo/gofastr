package filesplit

import "net/http"

func client(s *S) *http.Client { return s.hc }

func Fetch(s *S, tok string) error {
	req, err := http.NewRequest("GET", "https://x.example/api", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := client(s).Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
