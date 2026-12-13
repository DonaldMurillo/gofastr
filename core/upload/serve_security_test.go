package upload

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestServeGuard_XMLNeutralization pins UPLOAD-R1 (stored XSS, HIGH):
// ServeHandler's stored-XSS guard omits the XML family entirely.
//
// scriptableHead (serve.go:15-20) matches only text/html,
// application/xhtml and image/svg; scriptableExt (serve.go:26-32) lists
// only html/htm/xhtml/svg. But Go's http.DetectContentType classifies any
// body starting with "<?xml" as "text/xml; charset=utf-8"
// (go/src/net/http/sniff.go:85-88), and a browser navigated to an inline
// text/xml document still executes it: an uploaded doc.xml carrying
// <?xml-stylesheet type="text/xsl" href="style.xsl"?> pulls the second
// uploaded .xsl from the same upload origin and the transform output
// (HTML + <script>) runs in that origin. X-Content-Type-Options: nosniff
// suppresses content-type sniffing, not XSLT processing of a declared
// text/xml document.
//
// Doc context for triage: ServeHandler's comment (serve.go:49-51)
// enumerates the guard as "(HTML, XHTML, SVG)" and the code matches that
// enumeration exactly; the gap is that the enumeration misses the XML
// family, which the same comment's stated purpose ("stored-XSS guard ...
// so a browser downloads it instead of rendering it") and
// scriptableHead's own contract ("a content type a browser will render
// and execute as active content") are meant to cover.
//
// Mitigating host config (NOT applied by ServeHandler itself, and not
// applied by the documented default wiring exercised here): a host that
// sets AllowedExts/AllowedTypes excluding xml at the write side, or a
// strict CSP covering the upload route, blocks the chain.
//
// Assertions are deterministic guard outcomes (response headers), not
// browser behavior: both legs of the XML+XSLT chain must be forced to
// application/octet-stream + attachment like HTML/SVG already are
// (cf. TestServeHandlerNeutralizesHTML).
func TestServeGuard_XMLNeutralization(t *testing.T) {
	t.Parallel()
	storage := newTestLocalStorage(t, t.TempDir())

	cases := []struct {
		name string
		key  string
		body string
	}{
		{
			// Document leg: stylesheet PI points at a sibling upload.
			name: "xml document with stylesheet PI",
			key:  "report.xml",
			body: `<?xml version="1.0"?><?xml-stylesheet type="text/xsl" href="style.xsl"?><root/>`,
		},
		{
			// Stylesheet leg: XSLT whose transform emits HTML + script.
			name: "xsl stylesheet emitting script",
			key:  "style.xsl",
			body: `<xsl:stylesheet version="1.0" xmlns:xsl="http://www.w3.org/1999/XSL/Transform"><xsl:template match="/"><html><body><script>alert(1)</script></body></html></xsl:template></xsl:stylesheet>`,
		},
		{
			// Head leg alone: benign extension, but the sniffed type is
			// text/xml, so the same stylesheet chain applies regardless
			// of the key's extension.
			name: "xml body behind benign extension",
			key:  "notes.txt",
			body: `<?xml version="1.0"?><?xml-stylesheet type="text/xsl" href="style.xsl"?><root/>`,
		},
	}
	for _, tc := range cases {
		saveKey(t, storage, tc.key, tc.body)
	}
	h := mountServe(t, storage)
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/uploads/"+tc.key, nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Errorf("%s: status=%d, want 200", tc.key, rr.Code)
		}
		if ct := rr.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Errorf("%s (%s): Content-Type=%q, want application/octet-stream", tc.key, tc.name, ct)
		}
		if cd := rr.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
			t.Errorf("%s (%s): Content-Disposition=%q, want attachment", tc.key, tc.name, cd)
		}
	}
}

// TestServeGuard_ExtCaseFolding pins UPLOAD-R2 (doc/code drift): ext()'s
// doc comment (upload.go:211) promises "the lowercase file extension",
// but the body returns filepath.Ext verbatim, so its only consumer
// scriptableExt (serve.go:26-32) compares case-sensitively and an
// uppercase extension (payload.SVG, payload.HTML) skips the extension
// leg of the stored-XSS guard.
//
// Not exploitable standalone today (uppercase-ext HTML is still caught by
// the sniff leg), but the extension leg exists precisely because sniffing
// is unreliable (SVG sniffs as text/plain), so it must hold for every
// casing the write side accepts — and any future list addition (e.g. the
// xml/xsl entries UPLOAD-R1 calls for) is bypassable with .XML until the
// documented lowercasing is implemented.
func TestServeGuard_ExtCaseFolding(t *testing.T) {
	t.Parallel()

	for _, e := range []string{"HTML", "HTM", "XHTML", "SVG", "Svg"} {
		want := strings.ToLower(e)
		if got := ext("payload." + e); got != want {
			t.Errorf("ext(payload.%s) = %q, want %q (ext is documented to return the lowercase extension, upload.go:211)", e, got, want)
		}
		if !scriptableExt("payload." + e) {
			t.Errorf("scriptableExt(payload.%s) = false, want true (uppercase extension bypasses the stored-XSS guard's extension leg)", e)
		}
	}
}

// Property: the stored-XSS guard applies to HEAD requests at both
// serving paths, not only GET. A HEAD probe must report the same
// headers a GET would send (octet-stream + attachment + nosniff) and
// no body, on the non-seekable Get path and the RangeGetter path alike
// — otherwise a caching layer that HEAD-warms from these responses
// re-serves scriptable content as inline on the cached GET.
func TestServeGuardAppliesToHeadRequests(t *testing.T) {
	t.Parallel()

	local := newTestLocalStorage(t, t.TempDir())
	saveKey(t, local, "x.svg", "<svg onload=alert(1)>")
	saveKey(t, local, "y.html", "<html><script>alert(2)</script></html>")

	scenarios := []struct {
		name    string
		storage Storage
		key     string
	}{
		// nonSeekableStorage returns one fixed body for every key, so
		// it can only exercise the sniff leg.
		{"get path, sniff leg", nonSeekableStorage{data: "<html><script>alert(1)</script></html>"}, "y.html"},
		{"range path, sniff leg", local, "y.html"},
		{"range path, ext leg", local, "x.svg"},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			h := ServeHandler(sc.storage)
			req := httptest.NewRequest(http.MethodHead, "/uploads/"+sc.key, nil)
			req.SetPathValue("key", sc.key)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("HEAD status = %d, want 200", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
				t.Errorf("SECURITY: [serve] HEAD Content-Type = %q, want application/octet-stream. Attack: stored XSS — a browser-renderable type survives the guard on the HEAD path.", ct)
			}
			if cd := rec.Header().Get("Content-Disposition"); cd != "attachment" {
				t.Errorf("HEAD Content-Disposition = %q, want attachment", cd)
			}
			if nos := rec.Header().Get("X-Content-Type-Options"); nos != "nosniff" {
				t.Errorf("HEAD X-Content-Type-Options = %q, want nosniff", nos)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("HEAD carried a body of %d bytes", rec.Body.Len())
			}
		})
	}
}

// Property: ServeHandler forces archives, executables, SVG bodies without an
// .svg extension, extra scriptable extensions, and legacy trailing-dot keys
// to application/octet-stream + Content-Disposition: attachment across GET
// and HEAD and both Storage and RangeGetter paths.
func TestServeForcesDownloadDangerous(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		key     string
		body    string
		wantAtt bool
		localOK bool
	}{
		{"happy png inline", "photo.png", "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 32), false, true},
		{"svg body behind png ext", "avatar.png", `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`, true, true},
		{"zip archive", "bundle.zip", "PK\x03\x04" + strings.Repeat("\x00", 32), true, true},
		{"gzipped svg", "icon.svgz", "\x1f\x8b\x08\x00" + strings.Repeat("\x00", 32), true, true},
		{"executable extension", "script.js", "alert(document.domain);", true, true},
		{"pe binary behind bin ext", "tool.bin", "MZ\x90\x00\x03\x00\x00\x00\x04\x00", true, true},
		{"shtml extension", "page.shtml", "<!--#exec cmd=\"id\"-->", true, true},
		{"legacy trailing dot svg", "legacy.svg.", "<svg/>", true, false},
	}

	local := newTestLocalStorage(t, t.TempDir())
	for _, tc := range cases {
		if tc.localOK {
			saveKey(t, local, tc.key, tc.body)
		}
	}

	for _, tc := range cases {
		surfaces := []struct {
			name  string
			store Storage
		}{{"stream", nonSeekableStorage{data: tc.body}}}
		if tc.localOK {
			surfaces = append(surfaces, struct {
				name  string
				store Storage
			}{"range", local})
		}
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			for _, surface := range surfaces {
				t.Run(tc.name+"/"+method+"/"+surface.name, func(t *testing.T) {
					assertServeDisposition(t, surface.store, method, tc.key, tc.wantAtt)
				})
			}
		}
	}
}

func assertServeDisposition(t *testing.T, store Storage, method, key string, wantAtt bool) {
	t.Helper()
	h := ServeHandler(store)
	req := httptest.NewRequest(method, "/uploads/"+key, nil)
	req.SetPathValue("key", key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	cd := rec.Header().Get("Content-Disposition")
	if wantAtt {
		if ct != "application/octet-stream" {
			t.Errorf("Content-Type = %q, want application/octet-stream", ct)
		}
		if !strings.HasPrefix(cd, "attachment") {
			t.Errorf("Content-Disposition = %q, want attachment", cd)
		}
		return
	}
	if !strings.HasPrefix(ct, "image/png") {
		t.Errorf("happy PNG Content-Type = %q, want image/png", ct)
	}
	if cd != "" {
		t.Errorf("happy PNG got unexpected Content-Disposition = %q", cd)
	}
}
