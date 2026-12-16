package load

import "time"

// liveRecordVersion is one held record in a sync's answer: its version
// and its fields' new HTML.
type liveRecordVersion struct {
	V string            `json:"v"`
	F map[string]string `json:"f"`
}

// heldRecords is what the client holds of live fields, for a sync's recs
// and fields. The screens render no live field, so the client holds
// none; it sends the empty sets the browser sends. Called with c.mu held.
func (c *client) heldRecords() (map[string]map[string]string, map[string][]string) {
	return map[string]map[string]string{}, map[string][]string{}
}

// takeRecords applies a sync's records. Called with c.mu held.
func (c *client) takeRecords(syncAnswer, time.Time) {}
