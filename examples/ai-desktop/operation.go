package main

import "encoding/json"

type delta struct {
	Operation string `json:"operation"`
	Text      string `json:"text"`
}

// Caller holds mu. A delayed bridge request must never cancel a newer operation.
func (a *assistant) cancel(in json.RawMessage) {
	var req struct {
		Operation string `json:"operation"`
	}
	if a.stop != nil && a.operation != "" && json.Unmarshal(in, &req) == nil && req.Operation == a.operation {
		a.stop()
	}
}
