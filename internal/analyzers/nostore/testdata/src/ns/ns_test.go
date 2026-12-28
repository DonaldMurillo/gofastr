package ns

import (
	"encoding/json"
	"net/http"
)

func listInTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUser(w, r); !ok {
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"tokens": listTokens(r)})
}
