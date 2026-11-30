// want package:"strict\\(xmore.envelope\\)"

// Package xmore pins the spellings no other fixture holds: DecodeStrict
// as the strict site, a top-level walk covered by a deep walk, and a
// nested field that decodes itself.
package xmore

import (
	"encoding/json"
	"io"
	"strings"
	"time"
)

type envelope struct {
	Verb string `json:"verb"`
}

func DecodeStrict(r io.Reader, dst any) error {
	return json.NewDecoder(r).Decode(dst)
}

func strictSite(r io.Reader) (envelope, error) {
	var e envelope
	err := DecodeStrict(r, &e)
	return e, err
}

func laxSite(raw []byte) (envelope, error) {
	var e envelope
	err := json.Unmarshal(raw, &e) // want `lax decode of envelope, which this package also decodes strictly elsewhere`
	return e, err
}

func CheckTopLevelKeys(data []byte, fold func(string) string) error { return nil }

func CheckObjectKeys(data []byte, fold func(string) string) error { return nil }

type deep struct {
	Inner struct{ Name string } `json:"inner"`
}

// A deep walk in the same function covers the top-level one.
func bothWalks(raw []byte) (deep, error) {
	var v deep
	if err := CheckTopLevelKeys(raw, strings.ToLower); err != nil {
		return v, err
	}
	if err := CheckObjectKeys(raw, strings.ToLower); err != nil {
		return v, err
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

type stamped struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

// time.Time decodes itself through UnmarshalJSON: no keys inside it.
func selfDecoding(raw []byte) (stamped, error) {
	var v stamped
	if err := CheckTopLevelKeys(raw, strings.ToLower); err != nil {
		return v, err
	}
	err := json.Unmarshal(raw, &v)
	return v, err
}

// Only a test decodes testOnly strictly: production's lax decode is quiet.
type testOnly struct {
	Name string `json:"name"`
}

func laxTestOnly(raw []byte) (testOnly, error) {
	var t testOnly
	err := json.Unmarshal(raw, &t)
	return t, err
}
