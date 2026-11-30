// Package spellings holds the uncapped request-body reads the
// 2026-11-02 guard bash found unboundedbody blind to: the deprecated
// ioutil.ReadAll, io.CopyBuffer, ReadFrom on a buffer, the body read
// through bufio.NewReader, and a local alias of r.Body; and the other
// sinks and wrappers the rule lists: io.ReadFull, the xml and yaml
// decoders, bufio.NewReaderSize and io.TeeReader.
package spellings

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"io/ioutil"
	"net/http"

	"gopkg.in/yaml.v3"
)

func Deprecated(w http.ResponseWriter, r *http.Request) {
	b, _ := ioutil.ReadAll(r.Body) // want `reads an inbound request body with no size cap`
	w.Write(b)
}

func CopyBuffer(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	io.CopyBuffer(&buf, r.Body, make([]byte, 512)) // want `reads an inbound request body with no size cap`
	w.Write(buf.Bytes())
}

func ReadFrom(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	buf.ReadFrom(r.Body) // want `reads an inbound request body with no size cap`
	w.Write(buf.Bytes())
}

func Wrapped(w http.ResponseWriter, r *http.Request) {
	var v map[string]string
	json.NewDecoder(bufio.NewReader(r.Body)).Decode(&v) // want `reads an inbound request body with no size cap`
}

func Aliased(w http.ResponseWriter, r *http.Request) {
	body := r.Body
	b, _ := io.ReadAll(body) // want `reads an inbound request body with no size cap`
	w.Write(b)
}

func ReadFull(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 1<<30)
	io.ReadFull(r.Body, b) // want `reads an inbound request body with no size cap`
	w.Write(b)
}

func XML(w http.ResponseWriter, r *http.Request) {
	var v struct{}
	xml.NewDecoder(r.Body).Decode(&v) // want `reads an inbound request body with no size cap`
}

func YAML(w http.ResponseWriter, r *http.Request) {
	var v map[string]string
	yaml.NewDecoder(r.Body).Decode(&v) // want `reads an inbound request body with no size cap`
}

func ReaderSize(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(bufio.NewReaderSize(r.Body, 4096)) // want `reads an inbound request body with no size cap`
	w.Write(b)
}

func Tee(w http.ResponseWriter, r *http.Request) {
	var seen bytes.Buffer
	b, _ := io.ReadAll(io.TeeReader(r.Body, &seen)) // want `reads an inbound request body with no size cap`
	w.Write(b)
}

// Silent: an outbound response body is not an inbound request's.
func Outbound(w http.ResponseWriter, resp *http.Response) {
	b, _ := io.ReadAll(resp.Body)
	w.Write(b)
}

// Silent: capped first.
func Capped(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var buf bytes.Buffer
	buf.ReadFrom(r.Body)
	w.Write(buf.Bytes())
}
