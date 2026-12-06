package static

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/textproto"
	"path"
	"strings"
	"sync"
	"time"
)

type digestKey struct {
	name    string
	modTime int64
	size    int64
	ino     uint64
	ctime   int64
}

func keyOf(name string, stat fs.FileInfo) digestKey {
	ino, ctime := fileRevision(stat)
	return digestKey{name: name, modTime: stat.ModTime().UnixNano(), size: stat.Size(), ino: ino, ctime: ctime}
}

func (k digestKey) settled() bool {
	d := time.Since(time.Unix(0, k.ctime))
	return k.ctime == 0 || d >= time.Second || d < 0
}

type digestCache struct {
	done     sync.Map
	inflight sync.Map
	slots    chan struct{}
}

func newDigestCache() *digestCache {
	return &digestCache{slots: make(chan struct{}, backgroundHashSlots)}
}

const largeFileETagThreshold = 16 << 20

const backgroundHashSlots = 2

func fileETag(cache *digestCache, f fs.File, stat fs.FileInfo, name string, reopen func() (fs.File, error)) (string, bool, error) {
	key := keyOf(name, stat)
	settled := key.settled()
	if cache != nil {
		if v, ok := cache.done.Load(key); ok && settled {
			return v.(string), false, nil
		}
		if stat.Size() > largeFileETagThreshold {
			cache.hashInBackground(key, reopen)
			return "", false, nil
		}
	}
	etag, err := hashETag(f)
	if err != nil {
		return "", true, err
	}
	if cache != nil && settled {
		cache.done.Store(key, etag)
	}
	return etag, true, nil
}

func hashETag(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`, nil
}

func (c *digestCache) hashInBackground(key digestKey, open func() (fs.File, error)) {
	if _, running := c.inflight.LoadOrStore(key, struct{}{}); running {
		return
	}
	select {
	case c.slots <- struct{}{}:
	default:
		c.inflight.Delete(key)
		return
	}
	release := func() {
		<-c.slots
		c.inflight.Delete(key)
	}
	f, err := openRecovered(open)
	if err != nil {
		release()
		return
	}
	go func() {
		defer release()
		defer func() { _ = recover() }()
		defer f.Close()
		if !key.settled() {
			time.Sleep(time.Second)
			if !key.settled() {
				return
			}
		}
		if !sameRevision(f, key) {
			return
		}
		etag, err := hashETag(f)
		if err != nil || !sameRevision(f, key) {
			return
		}
		c.done.Store(key, etag)
	}()
}

func openRecovered(open func() (fs.File, error)) (f fs.File, err error) {
	defer func() {
		if r := recover(); r != nil {
			f, err = nil, fs.ErrInvalid
		}
	}()
	f, err = open()
	if err == nil && f == nil {
		err = fs.ErrNotExist
	}
	return f, err
}

func sameRevision(f fs.File, key digestKey) bool {
	st, err := f.Stat()
	return err == nil && keyOf(key.name, st) == key
}

func isKnownModTime(t time.Time) bool {
	return !t.IsZero() && !t.Equal(time.Unix(0, 0))
}

func setCacheHeaders(w http.ResponseWriter, etag string, modTime time.Time, maxAge time.Duration) {
	if maxAge > 0 {
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(maxAge.Seconds())))
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}

	if etag != "" {
		w.Header().Set("ETag", etag)
	}

	if isKnownModTime(modTime) {
		w.Header().Set("Last-Modified", modTime.UTC().Format(http.TimeFormat))
	}
}

// PreconditionStatus evaluates r's If-Match, If-Unmodified-Since,
// If-None-Match and If-Modified-Since preconditions against etag and
// modTime in RFC 9110 order, reading every field line of list-valued
// ETag headers. It returns 412, 304, or 0 when the request may proceed.
func PreconditionStatus(r *http.Request, etag string, modTime time.Time) int {
	known := isKnownModTime(modTime)
	if preconditionFailed(r, etag, modTime, known) {
		return http.StatusPreconditionFailed
	}
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead
	if !preconditionNotModified(r, etag, modTime, known, safe) {
		return 0
	}
	if !safe {
		return http.StatusPreconditionFailed
	}
	return http.StatusNotModified
}

func preconditionFailed(r *http.Request, etag string, modTime time.Time, known bool) bool {
	if im := headerList(r.Header, "If-Match"); im != "" {
		return !etagListMatch(im, etag, false)
	}
	if !known {
		return false
	}
	t, err := http.ParseTime(r.Header.Get("If-Unmodified-Since"))
	return err == nil && modTime.Truncate(time.Second).After(t)
}

func preconditionNotModified(r *http.Request, etag string, modTime time.Time, known, safe bool) bool {
	if inm := headerList(r.Header, "If-None-Match"); inm != "" {
		return etagListMatch(inm, etag, true)
	}
	if !safe || !known {
		return false
	}
	t, err := http.ParseTime(r.Header.Get("If-Modified-Since"))
	return err == nil && !modTime.Truncate(time.Second).After(t)
}

// NormalizeETagPreconditions returns r with any multi-line If-Match or
// If-None-Match header collapsed into one comma-separated field line so
// http.ServeContent and http.ServeFileFS evaluate every line. When neither
// header spans multiple lines, r is returned unchanged.
func NormalizeETagPreconditions(r *http.Request) *http.Request {
	imVals := r.Header.Values("If-Match")
	inmVals := r.Header.Values("If-None-Match")
	if len(imVals) <= 1 && len(inmVals) <= 1 {
		return r
	}
	r2 := r.Clone(r.Context())
	normalizeHeaderList(r2.Header, "If-Match", imVals)
	normalizeHeaderList(r2.Header, "If-None-Match", inmVals)
	return r2
}

func normalizeHeaderList(h http.Header, name string, vals []string) {
	if len(vals) <= 1 {
		return
	}
	joined := joinNonEmpty(vals)
	if joined == "" {
		h.Del(name)
		return
	}
	//gofastr:allow(controlbytes) rewrites the inbound request's own header, already CTL-checked by net/http; it never reaches a response or a log.
	h.Set(name, joined)
}

func headerList(h http.Header, name string) string {
	vals := h.Values(name)
	switch len(vals) {
	case 0:
		return ""
	case 1:
		return vals[0]
	default:
		return joinNonEmpty(vals)
	}
}

func joinNonEmpty(vals []string) string {
	var b strings.Builder
	for _, v := range vals {
		if v == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(", ")
		}
		b.WriteString(v)
	}
	return b.String()
}

// IfNoneMatch reports whether r's If-None-Match header lines name etag
// or "*", comparing weakly.
func IfNoneMatch(r *http.Request, etag string) bool {
	return etagListMatch(headerList(r.Header, "If-None-Match"), etag, true)
}

func etagListMatch(list, etag string, weak bool) bool {
	for {
		list = textproto.TrimString(list)
		switch {
		case list == "":
			return false
		case list[0] == ',':
			list = list[1:]
		case list[0] == '*':
			return true
		default:
			tag, rest, ok := scanETag(list)
			if !ok {
				return false
			}
			if etagMatches(tag, etag, weak) {
				return true
			}
			list = rest
		}
	}
}

func etagMatches(tag, current string, weak bool) bool {
	if current == "" {
		return false
	}
	if weak {
		return strings.TrimPrefix(tag, "W/") == strings.TrimPrefix(current, "W/")
	}
	return tag == current && tag[0] == '"'
}

func scanETag(s string) (tag, rest string, ok bool) {
	start := len(s) - len(strings.TrimPrefix(s, "W/"))
	if len(s) < start+2 || s[start] != '"' {
		return "", "", false
	}
	for i := start + 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return s[:i+1], s[i+1:], true
		case c == 0x21 || c >= 0x23 && c <= 0x7E || c >= 0x80:
		default:
			return "", "", false
		}
	}
	return "", "", false
}

// FingerprintURL inserts hash before filePath's extension:
// "/assets/app.js" becomes "/assets/app.<hash>.js".
func FingerprintURL(filePath, hash string) string {
	ext := path.Ext(filePath)
	base := strings.TrimSuffix(filePath, ext)
	return base + "." + hash + ext
}
