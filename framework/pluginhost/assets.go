package pluginhost

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/rootfs"
)

func framedCSP(origin string, csp []string, inline ...string) string {
	scriptSrc := origin
	for _, hash := range inline {
		scriptSrc += " '" + hash + "'"
	}
	seen := map[string]bool{}
	for _, kw := range csp {
		if !allowedCSPKeywords[kw] || seen[kw] {
			continue
		}
		seen[kw] = true
		scriptSrc += " " + kw
	}
	return "sandbox allow-scripts" +
		"; default-src " + origin +
		"; script-src " + scriptSrc +
		"; style-src " + origin + " 'unsafe-inline'" +
		"; img-src " + origin + " data:" +
		"; font-src " + origin + " data:" +
		"; connect-src 'none'" +
		"; form-action 'none'" +
		"; frame-ancestors " + origin +
		"; base-uri " + origin
}

func requestOrigin(r *http.Request) (string, bool) {
	scheme, ok := clientip.Scheme(r, clientip.TrustedFrom(r.Context()))
	if !ok {
		return "", false
	}
	host := r.Host
	if host == "" {
		host = "localhost"
	}
	if !validHost(host) {
		return "", false
	}
	return scheme + "://" + host, true
}

func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '-' || c == ':' || c == '[' || c == ']'
		if !ok {
			return false
		}
	}
	return true
}

// AssetSpec describes one asset served from a filesystem by [AssetServer].
type AssetSpec struct {
	// Name is the file in the fs.FS, served at prefix + "/" + Name.
	Name string

	// ContentType overrides the type derived from Name's extension.
	ContentType string

	// Framed marks the frame document and its sub-resources.
	Framed bool
}

// AssetServer serves a plugin's client assets with the platform's headers.
type AssetServer struct {
	prefix string
	specs  []AssetSpec
	fsys   fs.FS
	extra  []loadedAsset
	csp    []string
}

type preparedPayload struct {
	raw    []byte
	gz     []byte
	etag   string
	gzETag string
}

type loadedAsset struct {
	path        string
	contentType string
	framed      bool
	worker      *WorkerCSP
	inline      []string
	cache       CacheProfile
	payload     preparedPayload
}

const assetGzipThreshold = 512

func preparePayload(b []byte, contentType string) preparedPayload {
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:16])
	p := preparedPayload{
		raw:  b,
		etag: `"` + hash + `"`,
	}
	if len(b) >= assetGzipThreshold && isCompressibleAsset(contentType) {
		var buf bytes.Buffer
		buf.Grow(len(b) / 2)
		gw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
		if err == nil {
			if _, werr := gw.Write(b); werr == nil && gw.Close() == nil && buf.Len() < len(b) {
				p.gz = bytes.Clone(buf.Bytes())
				p.gzETag = `"` + hash + `-gzip"`
			}
		}
	}
	return p
}

func isCompressibleAsset(contentType string) bool {
	ct := contentType
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.ToLower(strings.TrimSpace(ct))
	if ct == "text/html" || ct == "application/xhtml+xml" {
		// Leave HTML uncompressed so response-rewriting middleware (urlprefix,
		// dev HTML injection) can inspect and rewrite bodies before outer
		// compression runs.
		return false
	}
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	switch ct {
	case "application/javascript",
		"application/json",
		"application/wasm",
		"application/xml",
		"image/svg+xml":
		return true
	}
	return false
}

// NewAssetServer serves specs from fsys, which must confine reads, under prefix.
func NewAssetServer(fsys fs.FS, prefix string, specs []AssetSpec) *AssetServer {
	return &AssetServer{prefix: prefix, specs: specs, fsys: fsys}
}

// WithCSP sets the framed script-src keywords from [Manifest.CSP].
func (s *AssetServer) WithCSP(tokens []string) *AssetServer {
	s.csp = tokens
	return s
}

// AddBytes serves b at route. It panics on an invalid option.
func (s *AssetServer) AddBytes(route, contentType string, framed bool, b []byte, opts ...AssetOption) {
	var o assetOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.worker != nil {
		if framed {
			panic("pluginhost: WithWorkerCSP on a framed asset: the framed policy is fixed by the platform — register the worker separately with framed=false")
		}
		if err := validateWorkerProfile(*o.worker); err != nil {
			panic(err.Error())
		}
	}
	if len(o.inline) > 0 && !framed {
		panic("pluginhost: WithInlineScript on an asset that is not framed: the host page's own policy decides its scripts")
	}
	if !o.cache.valid() {
		panic("pluginhost: unknown cache profile " + strconv.Itoa(int(o.cache)))
	}
	ct := resolveContentType(route, contentType)
	s.extra = append(s.extra, loadedAsset{
		path:        route,
		contentType: ct,
		framed:      framed,
		worker:      o.worker,
		inline:      o.inline,
		cache:       o.cache,
		payload:     preparePayload(b, ct),
	})
}

// Register mounts every asset on rt; it panics on specs with a nil fs.FS.
func (s *AssetServer) Register(rt *router.Router) {
	if s.fsys == nil && len(s.specs) > 0 {
		panic("pluginhost: AssetServer has " + strconv.Itoa(len(s.specs)) +
			" spec(s) but a nil fs.FS to read them from — pass the plugin's " +
			"embedded assets (ClientModule.Assets) to NewAssetServer, or use " +
			"ClientModule.AssetServer which supplies them")
	}
	for _, spec := range s.specs {
		path := joinPath(s.prefix, spec.Name)
		rt.Get(path, s.serveFS(spec))
	}
	for _, a := range s.extra {
		rt.Get(a.path, s.serveBytes(a))
	}
}

func joinPath(prefix, name string) string {
	if prefix == "" {
		return "/" + strings.TrimPrefix(name, "/")
	}
	if strings.HasSuffix(prefix, "/") {
		return prefix + strings.TrimPrefix(name, "/")
	}
	return prefix + "/" + strings.TrimPrefix(name, "/")
}

func isDiskBackedFS(orig, bound fs.FS) bool {
	if _, ok := rootfs.DiskFS(orig); ok {
		return true
	}
	f, err := bound.Open(".")
	if err != nil {
		return true
	}
	defer f.Close()
	_, isOSFile := f.(*os.File)
	return isOSFile
}

func (s *AssetServer) serveFS(spec AssetSpec) http.HandlerFunc {
	contentType := resolveContentType(spec.Name, spec.ContentType)
	assets, bindErr := confinedAssetFS(s.fsys)
	policy := responsePolicy{framed: spec.Framed, csp: s.csp}

	// Pre-read and pre-gzip immutable/embedded filesystems once at Register time
	// while keeping disk-backed roots dynamically read through os.Root.
	if bindErr == nil && !isDiskBackedFS(s.fsys, assets) {
		if b, err := fs.ReadFile(assets, spec.Name); err == nil { //gofastr:allow(rootread) only runs on non-disk embedded/in-memory filesystems verified by isDiskBackedFS
			prepared := preparePayload(b, contentType)
			return func(w http.ResponseWriter, r *http.Request) {
				writePreparedAsset(w, r, prepared, contentType, policy)
			}
		}
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if bindErr != nil {
			http.NotFound(w, r)
			return
		}
		b, err := fs.ReadFile(assets, spec.Name) //gofastr:allow(rootread) confinedAssetFS wraps disk roots with os.Root; other filesystems must be embedded or root-confined by the NewAssetServer contract
		if err != nil {
			http.NotFound(w, r)
			return
		}
		writeAsset(w, r, b, contentType, policy)
	}
}

func confinedAssetFS(fsys fs.FS) (fs.FS, error) {
	if _, ok := rootfs.DiskFS(fsys); !ok {
		return fsys, nil
	}
	directory, err := fsys.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	file, disk := directory.(*os.File)
	if !disk {
		return fsys, nil
	}
	identity, err := file.Stat()
	if err != nil {
		return nil, err
	}
	root, err := rootfs.Open(file.Name())
	if err != nil {
		return nil, err
	}
	bound, err := root.Stat(".")
	if err != nil {
		return nil, err
	}
	if !os.SameFile(identity, bound) {
		return nil, fs.ErrNotExist
	}
	return root.FS(), nil
}

func resolveContentType(name, declared string) string {
	if declared != "" {
		return declared
	}
	return static.DetectFromName(name)
}

func (s *AssetServer) serveBytes(a loadedAsset) http.HandlerFunc {
	policy := responsePolicy{
		framed: a.framed,
		csp:    s.csp,
		worker: a.worker,
		inline: a.inline,
		cache:  a.cache,
	}
	return func(w http.ResponseWriter, r *http.Request) {
		writePreparedAsset(w, r, a.payload, a.contentType, policy)
	}
}

type responsePolicy struct {
	framed bool
	csp    []string
	worker *WorkerCSP
	inline []string
	cache  CacheProfile
}

func writeAssetHeaders(w http.ResponseWriter, r *http.Request, contentType string, p responsePolicy) bool {
	h := w.Header()
	var origin string
	if p.framed {
		var ok bool
		origin, ok = requestOrigin(r)
		if !ok {
			i18n.HTTPError(w, r, http.StatusBadRequest, i18n.ReasonOriginRefused)
			return false
		}
	}
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", p.cache.cacheControl())
	if p.framed {
		h.Add("Vary", "Host, X-Forwarded-Proto")
		h.Del("X-Frame-Options")
		h.Set("Content-Security-Policy", framedCSP(origin, p.csp, p.inline...))
		h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	}
	if p.worker != nil {
		h.Set("Content-Security-Policy", workerCSP(*p.worker))
	}
	return true
}

func writePreparedAsset(w http.ResponseWriter, r *http.Request, p preparedPayload, contentType string, policy responsePolicy) {
	if !writeAssetHeaders(w, r, contentType, policy) {
		return
	}
	h := w.Header()
	useGzip := len(p.gz) > 0 && acceptsGzip(r.Header.Values("Accept-Encoding"))
	if len(p.gz) > 0 {
		h.Add("Vary", "Accept-Encoding")
	}
	etag := p.etag
	if useGzip {
		etag = p.gzETag
	}
	if etag != "" {
		h.Set("ETag", etag)
		inm := r.Header.Values("If-None-Match")
		if etagMatches(inm, etag) || (useGzip && etagMatches(inm, p.etag)) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if useGzip {
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", strconv.Itoa(len(p.gz)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(p.gz)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(p.raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(p.raw)
}

func writeAsset(w http.ResponseWriter, r *http.Request, b []byte, contentType string, p responsePolicy) {
	if !writeAssetHeaders(w, r, contentType, p) {
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func etagMatches(headers []string, etag string) bool {
	for _, header := range headers {
		for _, part := range strings.Split(header, ",") {
			part = strings.TrimSpace(part)
			if part == "*" || part == etag || strings.TrimPrefix(part, "W/") == etag {
				return true
			}
		}
	}
	return false
}

func acceptsGzip(headers []string) bool {
	for _, header := range headers {
		for _, part := range strings.Split(header, ",") {
			name, params, hasParams := strings.Cut(part, ";")
			if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
				continue
			}
			return !hasParams || encodingQuality(params) > 0
		}
	}
	return false
}

func encodingQuality(params string) float64 {
	q := 1.0
	for _, param := range strings.Split(params, ";") {
		k, v, ok := strings.Cut(param, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
			continue
		}
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			q = parsed
		}
	}
	return q
}
