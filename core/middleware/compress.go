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
	"github.com/DonaldMurillo/gofastr/internal/headerlist"
)

const compressMinBytes = 1024

const (
	compressCacheMaxBody  = 4 << 20
	compressCacheMaxBytes = 32 << 20
)

// Compress gzips text-like response bodies of at least 1 KiB for clients that accept gzip, giving the gzip representation its own ETag and Vary: Accept-Encoding.
func Compress() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
				next.ServeHTTP(w, r)
				return
			}
			serveCompressed(next, w, r)
		})
	}
}

func serveCompressed(next http.Handler, w http.ResponseWriter, r *http.Request) {
	vals := r.Header.Values("Accept-Encoding")
	var accepts bool
	switch len(vals) {
	case 0:
		accepts = false
	case 1:
		accepts = acceptsGzip(vals[0])
	default:
		accepts = acceptsGzip(strings.Join(vals, ","))
	}
	cw := &compressWriter{
		rw:             w,
		accepts:        accepts,
		gzipValidators: rewriteGzipPreconditions(r.Header, accepts),
		status:         http.StatusOK,
	}
	runCompressNext(next, cw, r)
	cw.finish()
}

// rewriteGzipPreconditions strips -gzip from If-None-Match and If-Match tags
// and returns the stripped If-None-Match ones for decide to match a 304 against.
func rewriteGzipPreconditions(h http.Header, accepts bool) string {
	if !accepts {
		return ""
	}
	validators := rewriteGzipETagList(h, "If-None-Match")
	rewriteGzipETagList(h, "If-Match")
	return validators
}

func runCompressNext(next http.Handler, cw *compressWriter, r *http.Request) {
	returned := false
	defer func() {
		if returned {
			return
		}
		if !cw.abort() {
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

const gzipETagSuffix = `-gzip"`

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	if header == "gzip" || header == "gzip, deflate, br" || header == "gzip, deflate, br, zstd" {
		return true
	}
	return parseAcceptsGzip(header)
}

func parseAcceptsGzip(header string) bool {
	gzipQ, starQ := -1.0, -1.0
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "x-gzip" && coding != "*" {
			continue
		}
		q := parseQValue(params)
		if coding == "*" {
			starQ = max(starQ, q)
		} else {
			gzipQ = max(gzipQ, q)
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
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				f = 0
			}
			q = f
		}
	}
	return q
}

func stripGzipETags(inm string) string {
	return strings.ReplaceAll(inm, gzipETagSuffix, `"`)
}

func rewriteGzipETagList(h http.Header, name string) string {
	list := headerlist.Combined(h, name)
	if !strings.Contains(list, gzipETagSuffix) {
		return ""
	}
	var rewritten []string
	for tag := range headerlist.ETags(list) {
		if strings.HasSuffix(tag, gzipETagSuffix) {
			rewritten = append(rewritten, stripGzipETags(tag))
		}
	}
	//gofastr:allow(controlbytes) rewrites the inbound request's own header, already CTL-checked by net/http; it never reaches a response or a log.
	h.Set(name, stripGzipETags(list))
	return strings.Join(rewritten, ", ")
}

func gzipETag(etag string) string {
	if !strings.HasSuffix(etag, `"`) {
		return etag
	}
	return strings.TrimSuffix(etag, `"`) + gzipETagSuffix
}

func compressibleType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	switch {
	case mt == "text/event-stream":
		return false
	case strings.HasPrefix(mt, "text/"):
		return true
	case strings.HasSuffix(mt, "+json"), strings.HasSuffix(mt, "+xml"):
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

var (
	gzipHeaderBytes      = [10]byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff}
	flateFinalEmptyBlock = [2]byte{0x03, 0x00}
)

const (
	flateStreamSlotCap  = 2
	flateStreamSlotWait = 15 * time.Millisecond
)

var (
	flateStreamSem = make(chan struct{}, flateStreamSlotCap)
	flateWriters   = sync.Pool{New: func() any {
		fw, _ := flate.NewWriter(nil, flate.BestSpeed)
		return fw
	}}
)

type compressWriter struct {
	rw             http.ResponseWriter
	accepts        bool
	gzipValidators string

	status      int
	wroteHeader bool
	decided     bool
	encoding    bool
	streaming   bool
	held        bool
	cacheable   bool
	passthrough bool
	hijacked    bool
	headerSent  bool
	buf         bytes.Buffer
	fw          *flate.Writer
	fwPooled    bool
	fwDirty     bool
	streamErr   error
	crc         uint32
	rawSize     uint32
}

func (w *compressWriter) ensureFlateWriter() {
	if w.fw != nil {
		return
	}
	w.fw, w.fwPooled = acquireFlateWriter(w.rw)
}

func (w *compressWriter) releaseFlateWriter() {
	if w.fw == nil {
		return
	}
	releaseFlateWriterHandle(w.fw, w.fwPooled)
	w.fwPooled = false
	w.fw = nil
}

func (w *compressWriter) Header() http.Header { return w.rw.Header() }

func (w *compressWriter) Unwrap() http.ResponseWriter { return w.rw }

// HintBodySize absorbs uncompressed body-size hints so an outer buffered writer
// does not pre-allocate the uncompressed length for a gzip-compressed body.
func (w *compressWriter) HintBodySize(int) {}

// AcceptsPrecompressedDeflate reports whether this response will splice
// precompressed deflate blocks (true when the client accepts gzip).
func (w *compressWriter) AcceptsPrecompressedDeflate() bool { return w.accepts }

func (w *compressWriter) WriteHeader(status int) {
	if w.wroteHeader || w.headerSent || w.decided {
		return
	}
	if status >= 100 && status < 200 {
		w.rw.WriteHeader(status)
		return
	}
	w.wroteHeader = true
	w.status = status
}

func (w *compressWriter) Write(p []byte) (int, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	w.wroteHeader = true
	if !w.decided {
		return w.writeUndecided(p)
	}
	if w.passthrough {
		return w.rw.Write(p)
	}
	if w.held {
		w.buf.Write(p)
		if w.buf.Len() > compressCacheMaxBody {
			if err := w.spill(false); err != nil {
				return 0, err
			}
		}
		return len(p), nil
	}
	if w.streamErr != nil {
		return 0, w.streamErr
	}
	return w.writeFlate(p)
}

func (w *compressWriter) WriteString(s string) (int, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}
	w.wroteHeader = true
	if !w.decided {
		return w.writeStringUndecided(s)
	}
	if w.passthrough {
		return io.WriteString(w.rw, s)
	}
	if w.held {
		w.buf.WriteString(s)
		if w.buf.Len() > compressCacheMaxBody {
			if err := w.spill(false); err != nil {
				return 0, err
			}
		}
		return len(s), nil
	}
	if w.streamErr != nil {
		return 0, w.streamErr
	}
	return w.writeFlateString(s)
}

func (w *compressWriter) writeStringUndecided(s string) (int, error) {
	if w.buf.Len() == 0 && len(s) >= compressMinBytes && !w.needsSniff() && w.eligible() && !w.holdsWhole() {
		if err := w.decide(true); err != nil {
			return 0, err
		}
		if w.passthrough {
			return io.WriteString(w.rw, s)
		}
		return w.writeFlateString(s)
	}
	w.buf.WriteString(s)
	if w.needsSniff() {
		if w.buf.Len() < sniffLen {
			return len(s), nil
		}
		w.sniff()
	}
	if !w.eligible() {
		if err := w.decide(false); err != nil {
			return 0, err
		}
		return len(s), nil
	}
	if err := w.maybeDecideBuffered(); err != nil {
		return 0, err
	}
	return len(s), nil
}

var flateChunkPool = sync.Pool{
	New: func() any {
		return new([4096]byte)
	},
}

func (w *compressWriter) writeFlateString(s string) (int, error) {
	if len(s) == 0 {
		return 0, nil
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
	if len(p) == 0 {
		return 0, nil
	}
	if w.streamErr != nil {
		return 0, w.streamErr
	}
	w.ensureFlateWriter()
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
		if !w.canFastPrecompressed(len(raw)) {
			return io.WriteString(w, raw)
		}
		if err := w.decide(true); err != nil {
			return 0, err
		}
	}
	if w.passthrough {
		return io.WriteString(w.rw, raw)
	}
	if w.streamErr != nil {
		return 0, w.streamErr
	}
	if w.held || !w.streaming {
		return io.WriteString(w, raw)
	}
	return w.writePrecompressedBlock(flateBytes, rawCRC, raw)
}

func (w *compressWriter) canFastPrecompressed(rawLen int) bool {
	return w.buf.Len()+rawLen >= compressMinBytes && !w.needsSniff() && w.eligible() && !w.holdsWhole()
}

func (w *compressWriter) writePrecompressedBlock(flateBytes []byte, rawCRC uint32, raw string) (int, error) {
	if w.streamErr != nil {
		return 0, w.streamErr
	}
	if w.fw != nil && w.fwDirty {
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

func (w *compressWriter) writeUndecided(p []byte) (int, error) {
	if w.canFastStream(p) {
		return w.fastStreamWrite(p)
	}
	w.buf.Write(p)
	if w.needsSniff() {
		if w.buf.Len() < sniffLen {
			return len(p), nil
		}
		w.sniff()
	}
	if !w.eligible() {
		if err := w.decide(false); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	if err := w.maybeDecideBuffered(); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *compressWriter) canFastStream(p []byte) bool {
	return w.buf.Len() == 0 && len(p) >= compressMinBytes && !w.needsSniff() && w.eligible() && !w.holdsWhole()
}

func (w *compressWriter) fastStreamWrite(p []byte) (int, error) {
	if err := w.decide(true); err != nil {
		return 0, err
	}
	if w.passthrough {
		return w.rw.Write(p)
	}
	return w.writeFlate(p)
}

func (w *compressWriter) maybeDecideBuffered() error {
	switch {
	case w.buf.Len() > compressCacheMaxBody:
		if err := w.decide(true); err != nil {
			return err
		}
		if w.held {
			return w.spill(false)
		}
	case w.buf.Len() >= compressMinBytes && !w.holdsWhole():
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
		firstChunk := int64(1)
		if w.needsSniff() {
			firstChunk = int64(sniffLen - w.buf.Len())
		}
		var err error
		copied, err = io.Copy(struct{ io.Writer }{w}, io.LimitReader(source, firstChunk))
		if err != nil || copied < firstChunk {
			return copied, err
		}
	}
	if !w.decided && (!w.accepts || !w.eligible()) {
		if err := w.decide(false); err != nil {
			return copied, err
		}
	}
	var rest int64
	var err error
	if w.passthrough {
		rest, err = io.Copy(w.rw, source)
	} else {
		rest, err = io.Copy(struct{ io.Writer }{w}, source)
	}
	return copied + rest, err
}

const sniffLen = 512

func (w *compressWriter) needsSniff() bool {
	h := w.Header()
	if _, ok := h["Content-Type"]; ok {
		return false
	}
	if h.Get("Content-Encoding") != "" || h.Get("Transfer-Encoding") != "" {
		return false
	}
	switch w.status {
	case http.StatusNoContent, http.StatusNotModified:
		return false
	}
	return true
}

func (w *compressWriter) sniff() {
	if w.buf.Len() > 0 && w.needsSniff() {
		w.Header().Set("Content-Type", http.DetectContentType(w.buf.Bytes()))
	}
}

func (w *compressWriter) eligible() bool {
	h := w.Header()
	switch w.status {
	case http.StatusNoContent, http.StatusPartialContent, http.StatusNotModified:
		return false
	}
	if ce := h.Get("Content-Encoding"); ce != "" && !strings.EqualFold(ce, "identity") {
		return false
	}
	if h.Get("Content-Range") != "" {
		return false
	}
	if !compressibleType(h.Get("Content-Type")) {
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
	if cacheControlImmutable(h) {
		return true
	}
	et := h.Get("ETag")
	return et != "" && !strings.HasPrefix(et, "W/")
}

func (w *compressWriter) spill(flushed bool) error {
	w.held, w.cacheable = false, false
	if flushed {
		weakenETag(w.Header())
	}
	return w.startStream()
}

func weakenETag(h http.Header) {
	if et := h.Get("ETag"); et != "" && !strings.HasPrefix(et, "W/") {
		h.Set("ETag", "W/"+et)
	}
}

func (w *compressWriter) decide(compress bool) error {
	if w.decided {
		return nil
	}
	w.decided = true
	h := w.Header()
	// A 304 must repeat Vary from the 200 even when ServeContent omits Content-Type.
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
		if w.buf.Len() > 0 {
			_, err := w.rw.Write(w.buf.Bytes())
			w.buf = bytes.Buffer{}
			return err
		}
		return nil
	}
	w.encoding = true
	h.Del("Content-Length")
	h.Del("Accept-Ranges")
	h.Set("Content-Encoding", "gzip")
	if et := h.Get("ETag"); et != "" {
		h.Set("ETag", gzipETag(et))
	}
	if w.holdsWhole() {
		w.held = true
		w.cacheable = cacheControlImmutable(h)
		return nil
	}
	return w.startStream()
}

func cacheControlImmutable(h http.Header) bool {
	return strings.Contains(strings.Join(h.Values("Cache-Control"), ","), "immutable")
}

func (w *compressWriter) startStream() error {
	w.sendHeader()
	if _, err := w.rw.Write(gzipHeaderBytes[:]); err != nil {
		w.streamErr = err
		w.buf.Reset()
		return err
	}
	w.streaming = true
	w.fwDirty = false
	w.crc = 0
	w.rawSize = 0
	if w.buf.Len() > 0 {
		_, err := w.writeFlate(w.buf.Bytes())
		w.buf = bytes.Buffer{}
		if err != nil {
			w.streamErr = err
			return err
		}
	}
	return nil
}

func (w *compressWriter) sendHeader() {
	if w.headerSent {
		return
	}
	w.headerSent = true
	w.rw.WriteHeader(w.status)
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
	if err := w.flushAndReleaseFlate(); err != nil {
		return err
	}
	if !w.headerSent {
		w.sendHeader()
	}
	return http.NewResponseController(w.rw).Flush()
}

func (w *compressWriter) flushAndReleaseFlate() error {
	if w.fw == nil {
		return nil
	}
	if w.fwDirty {
		if err := w.fw.Flush(); err != nil {
			w.streamErr = err
			return err
		}
		w.fwDirty = false
	}
	w.releaseFlateWriter()
	return nil
}

func (w *compressWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.headerSent || w.buf.Len() > 0 {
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
		w.decideAtFinish()
	}
	if w.held {
		w.finishHeld()
		return
	}
	w.closeGzipWriter()
	if !w.headerSent {
		w.sendHeader()
	}
}

func (w *compressWriter) decideAtFinish() {
	w.sniff()
	big := w.buf.Len() >= compressMinBytes
	if big && w.holdsWhole() && w.eligible() {
		_ = w.decide(true)
		return
	}
	if !big {
		w.Header().Del("Content-Length")
		if w.buf.Len() > 0 || w.status == http.StatusOK {
			w.Header().Set("Content-Length", strconv.Itoa(w.buf.Len()))
		}
	}
	_ = w.decide(big && w.eligible())
}

func (w *compressWriter) finishHeld() {
	var body []byte
	if w.cacheable {
		body = cachedGzip(w.buf.Bytes())
	} else {
		body = gzipBestSpeedPooled(w.buf.Bytes())
	}
	w.buf.Reset()
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.sendHeader()
	_, _ = w.rw.Write(body)
}

func (w *compressWriter) closeGzipWriter() {
	if !w.streaming {
		return
	}
	if w.streamErr == nil {
		var err error
		if w.fw != nil {
			err = w.fw.Close()
		} else {
			_, err = w.rw.Write(flateFinalEmptyBlock[:])
		}
		if err != nil {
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
	w.releaseFlateWriter()
	w.streaming = false
}

func (w *compressWriter) abort() bool {
	w.releaseFlateWriter()
	w.streaming = false
	w.buf.Reset()
	return w.headerSent
}

const crc32IEEEPoly uint32 = 0xedb88320

// crc32Pow2[k] is the GF(2) operator for shifting an IEEE CRC-32 by 2^k zero bytes.
var crc32Pow2 = func() [32][32]uint32 {
	var pow [32][32]uint32
	var odd, even [32]uint32
	odd[0] = crc32IEEEPoly
	row := uint32(1)
	for n := 1; n < 32; n++ {
		odd[n] = row
		row <<= 1
	}
	gf2MatrixSquare(&even, &odd)
	gf2MatrixSquare(&odd, &even)
	// odd is now shift-by-4-bits; one more square gives shift-by-8-bits (1 byte = 2^0 bytes).
	gf2MatrixSquare(&pow[0], &odd)
	for k := 1; k < 32; k++ {
		gf2MatrixSquare(&pow[k], &pow[k-1])
	}
	return pow
}()

func gf2MatrixTimes(mat *[32]uint32, vec uint32) uint32 {
	var sum uint32
	for i := 0; vec != 0; i++ {
		if vec&1 != 0 {
			sum ^= mat[i]
		}
		vec >>= 1
	}
	return sum
}

func gf2MatrixSquare(square, mat *[32]uint32) {
	for n := range 32 {
		square[n] = gf2MatrixTimes(mat, mat[n])
	}
}

func crc32Combine(crc1, crc2 uint32, len2 int) uint32 {
	if len2 <= 0 {
		return crc1
	}
	for bit, n := 0, uint64(len2); n != 0 && bit < len(crc32Pow2); bit++ {
		if n&1 != 0 {
			crc1 = gf2MatrixTimes(&crc32Pow2[bit], crc1)
		}
		n >>= 1
	}
	return crc1 ^ crc2
}

type abortedStream struct{ v any }

func (a abortedStream) Error() string { return textsafe.Recovered(a.v) }

func (a abortedStream) Unwrap() error { e, _ := a.v.(error); return e }

func addVary(h http.Header, token string) {
	for _, v := range h.Values("Vary") {
		for part := range strings.SplitSeq(v, ",") {
			p := strings.TrimSpace(part)
			if p == "*" || strings.EqualFold(p, token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}

const compressSeenMax = 4096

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

// gzipBestSem serializes one-shot BestCompression encodes on immutable cache
// misses so bursts never allocate multiple ~1.1 MiB compressors concurrently,
// while letting GC reclaim the writer after cold-start cache fills.
var gzipBestSem = make(chan struct{}, 1)

func acquireFlateWriter(dst io.Writer) (*flate.Writer, bool) {
	select {
	case flateStreamSem <- struct{}{}:
		fw := flateWriters.Get().(*flate.Writer)
		fw.Reset(dst)
		return fw, true
	default:
	}
	timer := time.NewTimer(flateStreamSlotWait)
	defer timer.Stop()
	select {
	case flateStreamSem <- struct{}{}:
		fw := flateWriters.Get().(*flate.Writer)
		fw.Reset(dst)
		return fw, true
	case <-timer.C:
		fw, _ := flate.NewWriter(dst, flate.BestSpeed)
		return fw, false
	}
}

func releaseFlateWriterHandle(fw *flate.Writer, pooled bool) {
	fw.Reset(io.Discard)
	if pooled {
		flateWriters.Put(fw)
		<-flateStreamSem
	}
}

func gzipBestSpeedPooled(body []byte) []byte {
	var out bytes.Buffer
	out.Write(gzipHeaderBytes[:])
	fw, pooled := acquireFlateWriter(&out)
	_, _ = fw.Write(body)
	_ = fw.Close()
	releaseFlateWriterHandle(fw, pooled)
	var trailer [8]byte
	binary.LittleEndian.PutUint32(trailer[0:4], crc32.ChecksumIEEE(body))
	binary.LittleEndian.PutUint32(trailer[4:8], uint32(len(body)))
	out.Write(trailer[:])
	return out.Bytes()
}

func gzipOnce(body []byte, level int) []byte {
	if level == gzip.BestCompression {
		gzipBestSem <- struct{}{}
		defer func() { <-gzipBestSem }()
	}
	var out bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&out, level)
	_, _ = zw.Write(body)
	_ = zw.Close()
	return bytes.Clone(out.Bytes())
}

func compressCacheLen() int {
	compressCache.Lock()
	defer compressCache.Unlock()
	return len(compressCache.entries)
}
