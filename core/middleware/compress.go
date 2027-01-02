package middleware

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/flatepool"
	"github.com/DonaldMurillo/gofastr/internal/headerlist"
)

const (
	compressMinBytes             = 1024
	compressCacheMaxBody         = 4 << 20
	compressCacheMaxBytes        = 32 << 20
	compressSeenMax              = 4096
	sniffLen                     = 512
	gzipETagSuffix               = `-gzip"`
	crc32IEEEPoly         uint32 = 0xedb88320
	flatePoolIdleTTL             = 250 * time.Millisecond
)

var (
	gzipHeaderBytes = [10]byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff}
	flateWriters    = flatepool.Cache{Level: flate.BestSpeed, IdleTTL: flatePoolIdleTTL}
	flateChunkPool  = sync.Pool{New: func() any { return new([4096]byte) }}
)

// Compress gzips text-like response bodies of at least 1 KiB for clients that accept gzip, giving the gzip representation its own ETag and Vary: Accept-Encoding.
func Compress() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
				next.ServeHTTP(w, r)
				return
			}
			accepts := acceptsGzip(strings.Join(r.Header.Values("Accept-Encoding"), ","))
			var validators string
			if accepts {
				validators = rewriteGzipETagList(r.Header, "If-None-Match")
				rewriteGzipETagList(r.Header, "If-Match")
			}
			cw := &compressWriter{rw: w, accepts: accepts, gzipValidators: validators, status: http.StatusOK}
			runCompressNext(next, cw, r)
			cw.finish()
		})
	}
}

func runCompressNext(next http.Handler, cw *compressWriter, r *http.Request) {
	returned := false
	defer func() {
		if returned || !cw.abort() {
			return
		}
		switch v := recover(); v {
		case nil:
		case http.ErrAbortHandler:
			panic(v)
		default:
			panic(abortedStream{v})
		}
	}()
	next.ServeHTTP(cw, r)
	returned = true
}

func acceptsGzip(header string) bool {
	switch header {
	case "":
		return false
	case "gzip", "gzip, deflate, br", "gzip, deflate, br, zstd":
		return true
	}
	gzipQ, starQ := -1.0, -1.0
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		switch strings.ToLower(strings.TrimSpace(coding)) {
		case "gzip", "x-gzip":
			gzipQ = max(gzipQ, parseQValue(params))
		case "*":
			starQ = max(starQ, parseQValue(params))
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

func parseQValue(params string) float64 {
	q := 1.0
	for p := range strings.SplitSeq(params, ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				f = 0
			}
			q = f
		}
	}
	return q
}

func rewriteGzipETagList(h http.Header, name string) string {
	list := headerlist.Combined(h, name)
	if !strings.Contains(list, gzipETagSuffix) {
		return ""
	}
	var rewritten []string
	for tag := range headerlist.ETags(list) {
		if strings.HasSuffix(tag, gzipETagSuffix) {
			rewritten = append(rewritten, strings.ReplaceAll(tag, gzipETagSuffix, `"`))
		}
	}
	//gofastr:allow(controlbytes) rewrites the inbound request's own header, already CTL-checked by net/http; it never reaches a response or a log.
	h.Set(name, strings.ReplaceAll(list, gzipETagSuffix, `"`))
	return strings.Join(rewritten, ", ")
}

func gzipETag(etag string) string {
	if s, ok := strings.CutSuffix(etag, `"`); ok {
		return s + gzipETagSuffix
	}
	return etag
}

func compressibleType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil || mt == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mt, "text/") || strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml") {
		return true
	}
	switch mt {
	case "application/javascript", "application/x-javascript", "application/ecmascript",
		"application/json", "application/manifest+json", "application/xml",
		"image/svg+xml", "application/wasm":
		return true
	}
	return false
}

type compressWriter struct {
	rw                                                                                         http.ResponseWriter
	gzipValidators                                                                             string
	status                                                                                     int
	accepts, wroteHeader, decided, held, cacheable, passthrough, hijacked, headerSent, fwDirty bool
	buf                                                                                        bytes.Buffer
	fw                                                                                         *flate.Writer
	streamErr                                                                                  error
	crc                                                                                        uint32
	rawSize                                                                                    uint32
	heldFlate                                                                                  []byte
	heldCRC                                                                                    uint32
	heldRaw                                                                                    string
}

func (w *compressWriter) Header() http.Header         { return w.rw.Header() }
func (w *compressWriter) Unwrap() http.ResponseWriter { return w.rw }

func (w *compressWriter) WriteHeader(status int) {
	if w.wroteHeader || w.headerSent || w.decided {
		return
	}
	if status >= 100 && status < 200 {
		w.rw.WriteHeader(status)
		return
	}
	w.wroteHeader, w.status = true, status
}

func (w *compressWriter) canFastStream(n int) bool {
	return w.buf.Len() == 0 && n >= compressMinBytes && !w.needsSniff() && w.eligible() && !w.holdsWhole()
}

func (w *compressWriter) writeUndecidedData(n int, toRW, toBuf, toFlate func() (int, error)) (int, error) {
	if w.canFastStream(n) {
		if err := w.decide(true); err != nil {
			return 0, err
		}
		if w.passthrough {
			return toRW()
		}
		return toFlate()
	}
	_, _ = toBuf()
	return w.afterBufWrite(n)
}

func (w *compressWriter) writeData(n int, toRW, toBuf, toFlate func() (int, error)) (int, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	w.wroteHeader = true
	if !w.decided {
		return w.writeUndecidedData(n, toRW, toBuf, toFlate)
	}
	if w.passthrough {
		return toRW()
	}
	if w.held {
		w.materializeHeldFlate()
		_, _ = toBuf()
		if w.buf.Len() > compressCacheMaxBody {
			if err := w.spill(false); err != nil {
				return 0, err
			}
		}
		return n, nil
	}
	return toFlate()
}

func (w *compressWriter) materializeHeldFlate() {
	if len(w.heldFlate) == 0 {
		return
	}
	_, _ = w.buf.WriteString(w.heldRaw)
	w.heldFlate, w.heldCRC, w.heldRaw = nil, 0, ""
}

func (w *compressWriter) afterBufWrite(n int) (int, error) {
	if w.needsSniff() {
		if w.buf.Len() < sniffLen {
			return n, nil
		}
		w.sniff()
	}
	if !w.eligible() {
		if err := w.decide(false); err != nil {
			return 0, err
		}
		return n, nil
	}
	if err := w.maybeDecideBuffered(); err != nil {
		return 0, err
	}
	return n, nil
}

func (w *compressWriter) Write(p []byte) (int, error) {
	return w.writeData(len(p),
		func() (int, error) { return w.rw.Write(p) },
		func() (int, error) { return w.buf.Write(p) },
		func() (int, error) { return w.writeFlate(p) },
	)
}

func (w *compressWriter) WriteString(s string) (int, error) {
	return w.writeData(len(s),
		func() (int, error) { return io.WriteString(w.rw, s) },
		func() (int, error) { return w.buf.WriteString(s) },
		func() (int, error) { return w.writeFlateString(s) },
	)
}

func (w *compressWriter) writeFlateString(s string) (int, error) {
	if w.streamErr != nil || len(s) == 0 {
		return 0, w.streamErr
	}
	chunk := flateChunkPool.Get().(*[4096]byte)
	defer flateChunkPool.Put(chunk)
	total := 0
	for len(s) > 0 {
		n := copy(chunk[:], s)
		written, err := w.writeFlate(chunk[:n])
		total += written
		if err != nil {
			return total, err
		}
		s = s[n:]
	}
	return total, nil
}

func (w *compressWriter) writeFlate(p []byte) (int, error) {
	if w.streamErr != nil || len(p) == 0 {
		return 0, w.streamErr
	}
	w.crc = crc32.Update(w.crc, crc32.IEEETable, p)
	w.rawSize += uint32(len(p))
	w.fwDirty = true
	n, err := w.fw.Write(p)
	if err != nil {
		w.streamErr = err
	}
	return n, err
}

func (w *compressWriter) WritePrecompressedDeflate(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	w.wroteHeader = true
	if len(flateBytes) == 0 {
		return io.WriteString(w, raw)
	}
	if !w.decided {
		if n, done, err := w.decidePrecompressed(flateBytes, rawCRC, raw); done {
			return n, err
		}
	}
	if w.passthrough {
		return io.WriteString(w.rw, raw)
	}
	if w.streamErr != nil {
		return 0, w.streamErr
	}
	if w.held || w.fw == nil {
		return io.WriteString(w, raw)
	}
	return w.writePrecompressedBlock(flateBytes, rawCRC, raw)
}

func (w *compressWriter) decidePrecompressed(flateBytes []byte, rawCRC uint32, raw string) (int, bool, error) {
	if w.buf.Len()+len(raw) < compressMinBytes || w.needsSniff() || !w.eligible() {
		n, err := io.WriteString(w, raw)
		return n, true, err
	}
	if w.holdsWhole() && w.buf.Len() > 0 {
		n, err := io.WriteString(w, raw)
		return n, true, err
	}
	if err := w.decide(true); err != nil {
		return 0, true, err
	}
	if !w.holdsWhole() {
		return 0, false, nil
	}
	if w.passthrough {
		n, err := io.WriteString(w.rw, raw)
		return n, true, err
	}
	w.heldFlate, w.heldCRC, w.heldRaw = flateBytes, rawCRC, raw
	return len(raw), true, nil
}

func (w *compressWriter) writePrecompressedBlock(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if w.fwDirty {
		if err := w.fw.Flush(); err != nil {
			w.streamErr = err
			return 0, err
		}
		w.fw.Reset(w.rw)
		w.fwDirty = false
	}
	if _, err := w.rw.Write(flateBytes); err != nil {
		w.streamErr = err
		return 0, err
	}
	w.crc = crc32Combine(w.crc, rawCRC, len(raw))
	w.rawSize += uint32(len(raw))
	return len(raw), nil
}

func (w *compressWriter) maybeDecideBuffered() error {
	if w.buf.Len() > compressCacheMaxBody {
		if err := w.decide(true); err != nil {
			return err
		}
		if w.held {
			return w.spill(false)
		}
	} else if w.buf.Len() >= compressMinBytes && !w.holdsWhole() {
		return w.decide(true)
	}
	return nil
}

func (w *compressWriter) ReadFrom(source io.Reader) (int64, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	var copied int64
	if !w.decided {
		first := int64(1)
		if w.needsSniff() {
			first = int64(sniffLen - w.buf.Len())
		}
		var err error
		if copied, err = io.Copy(struct{ io.Writer }{w}, io.LimitReader(source, first)); err != nil || copied < first {
			return copied, err
		}
	}
	if !w.decided && (!w.accepts || !w.eligible()) {
		if err := w.decide(false); err != nil {
			return copied, err
		}
	}
	dst := io.Writer(struct{ io.Writer }{w})
	if w.passthrough {
		dst = w.rw
	}
	rest, err := io.Copy(dst, source)
	return copied + rest, err
}

func (w *compressWriter) needsSniff() bool {
	h := w.Header()
	_, hasCT := h["Content-Type"]
	return !hasCT && h.Get("Content-Encoding") == "" && h.Get("Transfer-Encoding") == "" &&
		w.status != http.StatusNoContent && w.status != http.StatusNotModified
}

func (w *compressWriter) sniff() {
	if w.buf.Len() > 0 && w.needsSniff() {
		w.Header().Set("Content-Type", http.DetectContentType(w.buf.Bytes()))
	}
}

func (w *compressWriter) eligible() bool {
	if w.status == http.StatusNoContent || w.status == http.StatusPartialContent || w.status == http.StatusNotModified {
		return false
	}
	h := w.Header()
	if ce := h.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		return false
	}
	if h.Get("Content-Range") != "" || !compressibleType(h.Get("Content-Type")) {
		return false
	}
	if cl := h.Get("Content-Length"); cl != "" {
		if n, err := strconv.Atoi(cl); err == nil && n < compressMinBytes {
			return false
		}
	}
	return true
}

func (w *compressWriter) holdsWhole() bool {
	if !w.accepts || w.status != http.StatusOK {
		return false
	}
	h := w.Header()
	if strings.Contains(strings.Join(h.Values("Cache-Control"), ","), "immutable") {
		return true
	}
	et := h.Get("ETag")
	return et != "" && !strings.HasPrefix(et, "W/")
}

func (w *compressWriter) spill(flushed bool) error {
	w.held, w.cacheable = false, false
	if flushed {
		if et := w.Header().Get("ETag"); et != "" && !strings.HasPrefix(et, "W/") {
			w.Header().Set("ETag", "W/"+et)
		}
	}
	flateBytes, rawCRC, raw := w.heldFlate, w.heldCRC, w.heldRaw
	w.heldFlate, w.heldCRC, w.heldRaw = nil, 0, ""
	if err := w.startStream(); err != nil {
		return err
	}
	if len(flateBytes) > 0 {
		_, err := w.writePrecompressedBlock(flateBytes, rawCRC, raw)
		return err
	}
	return nil
}

func (w *compressWriter) decide(compress bool) error {
	if w.decided {
		return nil
	}
	w.decided = true
	h := w.Header()
	if w.status == http.StatusNotModified || compressibleType(h.Get("Content-Type")) {
		addVary(h, "Accept-Encoding")
	}
	if w.status == http.StatusNotModified {
		if et := h.Get("ETag"); headerlist.ETagListMatch(w.gzipValidators, et, true) {
			h.Set("ETag", gzipETag(et))
		}
	}
	if !compress || !w.accepts {
		w.passthrough = true
		w.sendHeader()
		if w.buf.Len() == 0 {
			return nil
		}
		_, err := w.rw.Write(w.buf.Bytes())
		w.buf = bytes.Buffer{}
		return err
	}
	h.Del("Content-Length")
	h.Del("Accept-Ranges")
	h.Set("Content-Encoding", "gzip")
	if et := h.Get("ETag"); et != "" {
		h.Set("ETag", gzipETag(et))
	}
	if w.holdsWhole() {
		w.held, w.cacheable = true, strings.Contains(strings.Join(h.Values("Cache-Control"), ","), "immutable")
		return nil
	}
	return w.startStream()
}

func (w *compressWriter) startStream() error {
	w.sendHeader()
	if _, err := w.rw.Write(gzipHeaderBytes[:]); err != nil {
		w.streamErr = err
		w.buf.Reset()
		return err
	}
	w.fw = flateWriters.Get()
	w.fw.Reset(w.rw)
	w.fwDirty, w.crc, w.rawSize = false, 0, 0
	if w.buf.Len() > 0 {
		_, err := w.writeFlate(w.buf.Bytes())
		w.buf = bytes.Buffer{}
		return err
	}
	return nil
}

func (w *compressWriter) sendHeader() {
	if !w.headerSent {
		w.headerSent = true
		w.rw.WriteHeader(w.status)
	}
}

func (w *compressWriter) Flush() { _ = w.FlushError() }

func (w *compressWriter) FlushError() error {
	if w.hijacked {
		return http.ErrHijacked
	}
	if !w.decided {
		w.sniff()
		if err := w.decide(w.eligible() && w.buf.Len() > 0); err != nil {
			return err
		}
	}
	if w.held {
		if err := w.spill(true); err != nil {
			return err
		}
	}
	if w.streamErr != nil {
		return w.streamErr
	}
	if w.fw != nil && w.fwDirty {
		if err := w.fw.Flush(); err != nil {
			w.streamErr = err
			return err
		}
	}
	w.sendHeader()
	return http.NewResponseController(w.rw).Flush()
}

func (w *compressWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.headerSent || w.buf.Len() > 0 || len(w.heldFlate) > 0 {
		return nil, nil, fmt.Errorf("compress: hijack after the response started")
	}
	conn, rw, err := http.NewResponseController(w.rw).Hijack()
	if err == nil {
		w.hijacked = true
	}
	return conn, rw, err
}

func (w *compressWriter) finish() {
	if w.hijacked {
		return
	}
	if !w.decided {
		w.finishUndecided()
	}
	if w.held {
		w.finishHeld()
		return
	}
	w.closeGzipWriter()
	w.sendHeader()
}

func (w *compressWriter) finishUndecided() {
	w.sniff()
	big := w.buf.Len() >= compressMinBytes
	if !big {
		w.Header().Del("Content-Length")
		if w.buf.Len() > 0 || w.status == http.StatusOK {
			w.Header().Set("Content-Length", strconv.Itoa(w.buf.Len()))
		}
	}
	_ = w.decide(big && w.eligible())
}

func (w *compressWriter) finishHeld() {
	if len(w.heldFlate) > 0 {
		w.finishHeldFlate()
		return
	}
	var body []byte
	if w.cacheable {
		body = cachedGzip(w.buf.Bytes())
	} else {
		body = gzipOnce(w.buf.Bytes(), gzip.DefaultCompression)
	}
	w.buf.Reset()
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.sendHeader()
	_, _ = w.rw.Write(body)
}

func (w *compressWriter) finishHeldFlate() {
	var tail [10]byte
	tail[0], tail[1] = 0x03, 0x00 // empty final RFC 1951 fixed-Huffman block
	binary.LittleEndian.PutUint32(tail[2:6], w.heldCRC)
	binary.LittleEndian.PutUint32(tail[6:10], uint32(len(w.heldRaw)))
	w.Header().Set("Content-Length", strconv.Itoa(len(gzipHeaderBytes)+len(w.heldFlate)+len(tail)))
	w.sendHeader()
	if _, err := w.rw.Write(gzipHeaderBytes[:]); err == nil {
		if _, err := w.rw.Write(w.heldFlate); err == nil {
			_, _ = w.rw.Write(tail[:])
		}
	}
	w.heldFlate, w.heldCRC, w.heldRaw = nil, 0, ""
}

func (w *compressWriter) putFlate() {
	if w.fw != nil {
		flateWriters.Put(w.fw)
		w.fw = nil
	}
}

func (w *compressWriter) closeGzipWriter() {
	if w.fw == nil {
		return
	}
	if w.streamErr == nil {
		if err := w.fw.Close(); err != nil {
			w.streamErr = err
		} else {
			var trailer [8]byte
			binary.LittleEndian.PutUint32(trailer[0:4], w.crc)
			binary.LittleEndian.PutUint32(trailer[4:8], w.rawSize)
			if _, err := w.rw.Write(trailer[:]); err != nil {
				w.streamErr = err
			}
		}
	}
	w.putFlate()
}

func (w *compressWriter) abort() bool {
	w.putFlate()
	w.buf.Reset()
	w.heldFlate, w.heldCRC, w.heldRaw = nil, 0, ""
	return w.headerSent
}

var crc32Pow2 = func() [32][32]uint32 {
	var pow [32][32]uint32
	var odd, even [32]uint32
	odd[0] = crc32IEEEPoly
	for n := 1; n < 32; n++ {
		odd[n] = 1 << (n - 1)
	}
	gf2MatrixSquare(&even, &odd)
	gf2MatrixSquare(&odd, &even)
	gf2MatrixSquare(&pow[0], &odd)
	for k := 1; k < 32; k++ {
		gf2MatrixSquare(&pow[k], &pow[k-1])
	}
	return pow
}()

func gf2MatrixTimes(mat *[32]uint32, vec uint32) uint32 {
	var sum uint32
	for i := 0; vec != 0; i, vec = i+1, vec>>1 {
		if vec&1 != 0 {
			sum ^= mat[i]
		}
	}
	return sum
}

func gf2MatrixSquare(square, mat *[32]uint32) {
	for n := range 32 {
		square[n] = gf2MatrixTimes(mat, mat[n])
	}
}

func crc32Combine(crc1, crc2 uint32, len2 int) uint32 {
	for bit, n := 0, uint64(max(len2, 0)); n != 0 && bit < len(crc32Pow2); bit, n = bit+1, n>>1 {
		if n&1 != 0 {
			crc1 = gf2MatrixTimes(&crc32Pow2[bit], crc1)
		}
	}
	return crc1 ^ crc2
}

type abortedStream struct{ v any }

func (a abortedStream) Error() string { return textsafe.Recovered(a.v) }
func (a abortedStream) Unwrap() error { e, _ := a.v.(error); return e }

func addVary(h http.Header, token string) {
	for _, v := range h.Values("Vary") {
		for part := range strings.SplitSeq(v, ",") {
			if p := strings.TrimSpace(part); p == "*" || strings.EqualFold(p, token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}

var compressCache = struct {
	sync.Mutex
	entries map[[sha256.Size]byte][]byte
	order   [][sha256.Size]byte
	bytes   int
	seen    map[[sha256.Size]byte]struct{}
}{entries: map[[sha256.Size]byte][]byte{}, seen: map[[sha256.Size]byte]struct{}{}}

func cachedGzip(body []byte) []byte {
	key := sha256.Sum256(body)
	compressCache.Lock()
	if gz, ok := compressCache.entries[key]; ok {
		compressCache.Unlock()
		return gz
	}
	_, again := compressCache.seen[key]
	if !again {
		if len(compressCache.seen) >= compressSeenMax {
			clear(compressCache.seen)
		}
		compressCache.seen[key] = struct{}{}
	}
	compressCache.Unlock()
	gz := gzipOnce(body, gzip.BestCompression)
	if !again {
		return gz
	}
	compressCache.Lock()
	defer compressCache.Unlock()
	delete(compressCache.seen, key)
	if _, ok := compressCache.entries[key]; !ok && len(gz) <= compressCacheMaxBody {
		for compressCache.bytes+len(gz) > compressCacheMaxBytes && len(compressCache.order) > 0 {
			old := compressCache.order[0]
			compressCache.order = compressCache.order[1:]
			compressCache.bytes -= len(compressCache.entries[old])
			delete(compressCache.entries, old)
		}
		compressCache.entries[key] = gz
		compressCache.order = append(compressCache.order, key)
		compressCache.bytes += len(gz)
	}
	return gz
}

var (
	gzipDefaultWriters = sync.Pool{New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return zw
	}}
	gzipBestWriters = sync.Pool{New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestCompression)
		return zw
	}}
)

func gzipOnce(body []byte, level int) []byte {
	var out bytes.Buffer
	if n := len(body) / 4; n > 64 {
		out.Grow(n)
	}
	var pool *sync.Pool
	switch level {
	case gzip.DefaultCompression:
		pool = &gzipDefaultWriters
	case gzip.BestCompression:
		pool = &gzipBestWriters
	}
	var zw *gzip.Writer
	if pool != nil {
		zw = pool.Get().(*gzip.Writer)
		zw.Reset(&out)
	} else {
		zw, _ = gzip.NewWriterLevel(&out, level)
	}
	_, _ = zw.Write(body)
	_ = zw.Close()
	if pool != nil {
		zw.Reset(io.Discard)
		pool.Put(zw)
	}
	return out.Bytes()
}

func compressCacheLen() int {
	compressCache.Lock()
	defer compressCache.Unlock()
	return len(compressCache.entries)
}
