package ui

import (
	"strings"
	"testing"
)

func TestPipelineImageRequiresFallback(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	PipelineImage(PipelineImageConfig{Alt: "x", Width: 1, Height: 1})
	t.Fatal("expected panic with empty Fallback")
}

func TestPipelineImageRequiresAlt(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	PipelineImage(PipelineImageConfig{Fallback: "/x.jpg", Width: 1, Height: 1})
	t.Fatal("expected panic with empty Alt")
}

func TestPipelineImageOnlyWidthMissing(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Height: 200,
	})
	out := string(h)
	if strings.Contains(out, `width=`) {
		t.Errorf("Width=0 should be omitted; got width attribute: %q", out)
	}
	if !strings.Contains(out, `height="200"`) {
		t.Errorf("Height=200 should be emitted: %q", out)
	}
}

func TestPipelineImageOnlyHeightMissing(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 300,
	})
	out := string(h)
	if !strings.Contains(out, `width="300"`) {
		t.Errorf("Width=300 should be emitted: %q", out)
	}
	if strings.Contains(out, `height=`) {
		t.Errorf("Height=0 should be omitted; got height attribute: %q", out)
	}
}

func TestPipelineImageZeroDimensionsRendersGracefully(t *testing.T) {
	t.Parallel()
	// User-generated content sometimes has missing width/height (old DB
	// rows pre-migration, malformed uploads). The component must not
	// panic. That crashes the render pipeline. Instead it emits an
	// <img> without intrinsic dimensions and accepts the CLS cost.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("zero dims should not panic; got %v", r)
		}
	}()
	h := PipelineImage(PipelineImageConfig{Fallback: "/x.jpg", Alt: "x"})
	out := string(h)
	if !strings.Contains(out, "/x.jpg") {
		t.Errorf("expected fallback src in output, got %q", out)
	}
	// Should NOT have width="0" or height="0". Omit instead.
	if strings.Contains(out, `width="0"`) || strings.Contains(out, `height="0"`) {
		t.Errorf("zero dims should be omitted, not emitted; got %q", out)
	}
}

func TestPipelineImageEmitsOneSourcePerType(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/photo-md.jpg",
		Alt:      "scenic",
		Width:    800, Height: 600,
		Sources: []PipelineSource{
			{URL: "/photo-sm.webp", Width: 320, Type: "image/webp"},
			{URL: "/photo-md.webp", Width: 800, Type: "image/webp"},
			{URL: "/photo-lg.webp", Width: 1600, Type: "image/webp"},
			{URL: "/photo-sm.jpg", Width: 320, Type: "image/jpeg"},
			{URL: "/photo-md.jpg", Width: 800, Type: "image/jpeg"},
			{URL: "/photo-lg.jpg", Width: 1600, Type: "image/jpeg"},
		},
	})
	out := string(h)
	if n := strings.Count(out, "<source"); n != 2 {
		t.Errorf("<source> elements = %d, want one per type (2):\n%s", n, out)
	}
	mustContain(t, h, `type="image/webp"`)
	mustContain(t, h, `type="image/jpeg"`)
	mustContain(t, h, "/photo-sm.webp 320w, /photo-md.webp 800w, /photo-lg.webp 1600w")
	mustContain(t, h, "/photo-sm.jpg 320w, /photo-md.jpg 800w, /photo-lg.jpg 1600w")
	// WebP <source> must appear before JPEG <source> so legacy browsers
	// fall through correctly.
	if iWebP, iJPEG := strings.Index(out, "image/webp"), strings.Index(out, "image/jpeg"); iWebP < 0 || iJPEG < 0 || iWebP > iJPEG {
		t.Errorf("WebP source must precede JPEG source; got webp@%d jpeg@%d", iWebP, iJPEG)
	}
}

func TestPipelineImageRendersPlaceholderDataURL(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 100, Height: 50,
		Placeholder: "data:image/jpeg;base64,Zm9v",
	})
	// The placeholder is a stacked element, not an attribute for someone
	// else to hydrate. See image_placeholder_test.go for the full contract.
	mustContain(t, h, `class="fui-image__lqip"`)
	mustContain(t, h, `src="data:image/jpeg;base64,Zm9v"`)
}

// A BlurHash is not an image until it is decoded; framework/image
// .BlurHashDataURL does that. Handing the raw hash to the component used to
// emit a data-blurhash attribute that nothing consumed, so it silently did
// nothing at all.
func TestPipelineImageRefusesRawBlurHash(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 100, Height: 50,
		Placeholder: "LEHV6nWB2yk8pyo0adR*.7kCMdnj",
	})
	out := string(h)
	if strings.Contains(out, "LEHV6nWB") {
		t.Errorf("raw BlurHash leaked into the markup: %s", out)
	}
	if classTokenPresent(out, "fui-image__lqip") {
		t.Errorf("raw BlurHash must not render a placeholder: %s", out)
	}
}

func TestPipelineImageHonoursSizes(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 100, Height: 50,
		Sources: []PipelineSource{{URL: "/p.webp", Width: 100, Type: "image/webp"}},
		Sizes:   "(min-width: 1024px) 1024px, 100vw",
	})
	mustContain(t, h, `sizes="(min-width: 1024px) 1024px, 100vw"`)
}

func TestPipelineImageDefaultsToLazyLoading(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
	})
	mustContain(t, h, `loading="lazy"`)
}

func TestPipelineImageEagerFlipsLoading(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1, Eager: true,
	})
	mustContain(t, h, `loading="eager"`)
}

func TestPipelineImageSortsByWidthWithinType(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "/p-lg.webp", Width: 1600, Type: "image/webp"},
			{URL: "/p-sm.webp", Width: 320, Type: "image/webp"},
			{URL: "/p-md.webp", Width: 800, Type: "image/webp"},
		},
	})
	mustContain(t, h, "/p-sm.webp 320w, /p-md.webp 800w, /p-lg.webp 1600w")
}

// TestPipelineSourcesFromHeaders pins the typed-bridge helper: given
// the headers from a VariantSet pipeline and a URL function, produce
// the PipelineSource slice without re-deriving MIME or width from
// filenames in caller code.
func TestPipelineSourcesFromHeaders(t *testing.T) {
	t.Parallel()
	headers := []HeaderInfo{
		{Name: "photo-sm.jpg", Width: 320, MIME: "image/jpeg"},
		{Name: "photo-md.webp", Width: 800, MIME: "image/webp"},
	}
	got := PipelineSourcesFromHeaders(headers, func(name string) string {
		return "/uploads/" + name
	})
	if len(got) != 2 {
		t.Fatalf("len=%d, want 2", len(got))
	}
	if got[0] != (PipelineSource{URL: "/uploads/photo-sm.jpg", Width: 320, Type: "image/jpeg"}) {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1] != (PipelineSource{URL: "/uploads/photo-md.webp", Width: 800, Type: "image/webp"}) {
		t.Errorf("got[1] = %+v", got[1])
	}
}

func TestPipelineImageDedupesIdenticalSources(t *testing.T) {
	t.Parallel()
	// Two PipelineSource entries with the same (URL, Width, Type)
	// must collapse to one srcset candidate: duplicates are invalid
	// per the HTML spec ("each candidate must have a unique width
	// descriptor within the same source").
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "/a.webp", Width: 100, Type: "image/webp"},
			{URL: "/a.webp", Width: 100, Type: "image/webp"},
		},
	})
	mustContain(t, h, "/a.webp 100w")
	if c := strings.Count(string(h), "/a.webp 100w"); c != 1 {
		t.Errorf("expected one srcset candidate, got %d", c)
	}
}

// TestPipelineImageEncodesSrcsetURLCommas pins the fix that prevents
// a URL containing a literal comma from being split into multiple
// malformed candidates by the browser's srcset parser. Realistic for
// storage keys like '/uploads/2024,Q1/photo.webp' or presigned URLs
// that embed comma-separated signature params.
func TestPipelineImageEncodesSrcsetURLCommas(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "/uploads/2024,Q1/photo-100.webp", Width: 100, Type: "image/webp"},
			{URL: "/uploads/2024,Q1/photo-200.webp", Width: 200, Type: "image/webp"},
		},
	})
	s := string(h)
	if strings.Contains(s, "2024,Q1") {
		t.Fatalf("raw comma left in srcset URL — browser will split candidate:\n%s", s)
	}
	mustContain(t, h, "/uploads/2024%2CQ1/photo-100.webp 100w")
	mustContain(t, h, "/uploads/2024%2CQ1/photo-200.webp 200w")
}

// TestPipelineImageTypeEscaped: Source.Type that contains > and "
// must be HTML-escaped, not interpolated into the type attribute
// literally. Pins the XSS guard.
func TestPipelineImageTypeEscaped(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/x.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "/a.webp", Width: 100, Type: `image/webp"><script>alert(1)</script>`},
		},
	})
	s := string(h)
	if strings.Contains(s, "<script>") {
		t.Fatalf("Type attribute not escaped — XSS possible: %s", s)
	}
	if !strings.Contains(s, "&lt;script&gt;") && !strings.Contains(s, "&quot;") {
		t.Fatalf("expected escaped output; got: %s", s)
	}
}

func TestPipelineImageSkipsInvalidSources(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/p.jpg", Alt: "x", Width: 1, Height: 1,
		Sources: []PipelineSource{
			{URL: "", Width: 100, Type: "image/webp"},        // empty URL
			{URL: "/p.webp", Width: 0, Type: "image/webp"},   // zero width
			{URL: "/p.webp", Width: 100, Type: ""},           // empty type
			{URL: "/p.webp", Width: 100, Type: "image/webp"}, // valid
		},
	})
	// Only the valid entry should appear in srcset.
	mustContain(t, h, "/p.webp 100w")
	out := string(h)
	if strings.Count(out, "<source ") != 1 {
		t.Errorf("expected exactly one <source>, got %d:\n%s", strings.Count(out, "<source "), out)
	}
}

// safety.go documents safeImageURL as the guard for "<img src> AND image
// srcsets, which additionally accept an inline raster data: URI", so a
// data: URI reaching a srcset is by design. encodeSrcsetURL used to
// percent-escape every comma, including the one that separates a data:
// URI's media type from its payload, admitted by the allow-list, then
// destroyed by the emitter, so the candidate silently decoded to nothing.
const pngDataURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func TestSrcsetKeepsDataURIDelimiter(t *testing.T) {
	t.Parallel()
	if safeImageURL(pngDataURL) == "" {
		t.Fatal("precondition: safeImageURL must admit an inline raster data: URI")
	}

	out := string(OptimizedImage(OptimizedImageConfig{
		Src:     "/fallback.png",
		Alt:     "x",
		Width:   10,
		Height:  10,
		Sources: []ImageSource{{URL: pngDataURL, Width: 10}},
	}))

	if !strings.Contains(out, "srcset=") {
		t.Fatalf("precondition: expected a srcset in the rendered <picture>: %s", out)
	}
	if strings.Contains(out, "base64%2C") {
		t.Errorf("data: URI payload delimiter was percent-escaped. Rendered: %s", out)
	}
	if !strings.Contains(out, pngDataURL) {
		t.Errorf("data: URI did not survive into the srcset. Rendered: %s", out)
	}
}

func TestSrcsetEscapesDataPayloadCommas(t *testing.T) {
	t.Parallel()
	const dataURL = "data:image/png,payload,"
	if safeImageURL(dataURL) == "" {
		t.Fatal("precondition: safeImageURL must admit the inline raster data URI")
	}

	tests := map[string]string{
		"optimized": string(OptimizedImage(OptimizedImageConfig{
			Src:    "/fallback.png",
			Alt:    "x",
			Width:  10,
			Height: 10,
			Sources: []ImageSource{
				{URL: dataURL, Width: 640},
				{URL: "/real-1280.png", Width: 1280},
			},
		})),
		"pipeline": string(PipelineImage(PipelineImageConfig{
			Fallback: "/fallback.png",
			Alt:      "x",
			Width:    10,
			Height:   10,
			Sources: []PipelineSource{
				{URL: dataURL, Width: 640, Type: "image/png"},
				{URL: "/real-1280.png", Width: 1280, Type: "image/png"},
			},
		})),
	}

	for name, out := range tests {
		t.Run(name, func(t *testing.T) {
			const want = `srcset="data:image/png,payload%2C 640w, /real-1280.png 1280w"`
			if !strings.Contains(out, want) {
				t.Fatalf("data payload comma was not escaped:\n%s", out)
			}
		})
	}
}

func TestPipelineImageExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := PipelineImage(PipelineImageConfig{
		Fallback: "/img.jpg", Alt: "A", Width: 10, Height: 10,
		ExtraAttrs: map[string]string{"data-test": "hook"},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("PipelineImage root missing data-test:\n%s", root)
	}
}
