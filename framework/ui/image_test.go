package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestOptimizedImageRequiresSrc(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	OptimizedImage(OptimizedImageConfig{Alt: "x", Width: 1, Height: 1})
	t.Fatal("expected panic with empty Src")
}

func TestOptimizedImageRequiresAlt(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	OptimizedImage(OptimizedImageConfig{Src: "/x.png", Width: 1, Height: 1})
	t.Fatal("expected panic with empty Alt and non-decorative")
}

func TestOptimizedImageRequiresWidthAndHeight(t *testing.T) {
	t.Parallel()
	defer func() { recover() }()
	OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x"})
	t.Fatal("expected panic without Width/Height (CLS)")
}

func TestOptimizedImageEmitsLazyLoadingByDefault(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{Src: "/x.png", Alt: "x", Width: 100, Height: 50})
	mustContain(t, h, `loading="lazy"`)
	mustContain(t, h, `decoding="async"`)
	mustContain(t, h, `width="100"`)
	mustContain(t, h, `height="50"`)
}

func TestOptimizedImageEagerLoading(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/x.png", Alt: "x", Width: 1, Height: 1, Eager: true,
	})
	mustContain(t, h, `loading="eager"`)
}

func TestOptimizedImageHighPriority(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true,
	})
	mustContain(t, h, `fetchpriority="high"`)
}

func TestOptimizedImagePictureWithSrcset(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/x@1x.png", Alt: "x", Width: 200, Height: 100,
		Sources: []ImageSource{
			{URL: "/x@1x.png", Width: 200},
			{URL: "/x@2x.png", Width: 400},
		},
	})
	mustContain(t, h, "<picture")
	mustContain(t, h, `srcset="/x@1x.png 200w, /x@2x.png 400w"`)
	mustContain(t, h, `sizes="100vw"`)
}

func TestOptimizedImageCustomSizes(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/a.png", Alt: "x", Width: 1, Height: 1,
		Sources: []ImageSource{{URL: "/a.png", Width: 200}},
		Sizes:   "(min-width: 768px) 50vw, 100vw",
	})
	mustContain(t, h, `sizes="(min-width: 768px) 50vw, 100vw"`)
}

func TestOptimizedImageAspectAndFitClasses(t *testing.T) {
	t.Parallel()
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/a.png", Alt: "x", Width: 1, Height: 1,
		Aspect: ImageAspect16x9, Fit: ImageFitContain, Rounded: true,
	})
	for _, want := range []string{"fui-image--aspect-16-9", "fui-image--fit-contain", "fui-image--rounded"} {
		mustContain(t, h, want)
	}
}

func TestOptimizedImageDecorativeAllowsEmptyAlt(t *testing.T) {
	t.Parallel()
	// Opt-in via class hook: should not panic.
	h := OptimizedImage(OptimizedImageConfig{
		Src: "/a.png", Alt: "", Width: 1, Height: 1, Class: "fui-image--decorative",
	})
	if !strings.Contains(string(h), `alt=""`) {
		t.Fatalf("decorative image must keep empty alt:\n%s", h)
	}
}

func TestOptimizedImageExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	extra := map[string]string{"data-test": "hook"}
	for name, h := range map[string]render.HTML{
		"single": OptimizedImage(OptimizedImageConfig{
			Src: "/a.png", Alt: "a", Width: 1, Height: 1, ExtraAttrs: extra,
		}),
		"picture": OptimizedImage(OptimizedImageConfig{
			Src: "/a.png", Alt: "a", Width: 1, Height: 1,
			Sources: []ImageSource{{URL: "/a-2x.png", Width: 2}}, ExtraAttrs: extra,
		}),
	} {
		root := string(h)[:strings.Index(string(h), ">")+1]
		if !strings.Contains(root, `data-test="hook"`) {
			t.Errorf("%s root missing data-test:\n%s", name, root)
		}
	}
}

func TestImageHighPriorityLoadsEagerly(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]render.HTML{
		"optimized": OptimizedImage(OptimizedImageConfig{
			Src: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true,
		}),
		"pipeline": PipelineImage(PipelineImageConfig{
			Fallback: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true,
		}),
	} {
		t.Run(name, func(t *testing.T) {
			mustContain(t, h, `fetchpriority="high"`)
			mustContain(t, h, `loading="eager"`)
			if strings.Contains(string(h), `loading="lazy"`) {
				t.Fatalf("HighPriority image is lazy:\n%s", h)
			}
		})
	}
}

func TestImageLowPriority(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]render.HTML{
		"optimized": OptimizedImage(OptimizedImageConfig{
			Src: "/x.png", Alt: "x", Width: 1, Height: 1, LowPriority: true,
		}),
		"pipeline": PipelineImage(PipelineImageConfig{
			Fallback: "/x.png", Alt: "x", Width: 1, Height: 1, LowPriority: true,
		}),
	} {
		t.Run(name, func(t *testing.T) {
			mustContain(t, h, `fetchpriority="low"`)
			mustContain(t, h, `loading="lazy"`)
		})
	}
	both := OptimizedImage(OptimizedImageConfig{
		Src: "/x.png", Alt: "x", Width: 1, Height: 1, HighPriority: true, LowPriority: true,
	})
	if strings.Contains(string(both), `fetchpriority="low"`) {
		t.Fatalf("HighPriority must win over LowPriority:\n%s", both)
	}
}

func TestAvatarImageHasDimensions(t *testing.T) {
	t.Parallel()
	for size, px := range map[AvatarSize]string{AvatarSm: "24", AvatarMd: "40", AvatarLg: "48", AvatarXl: "64"} {
		h := Avatar(AvatarConfig{Name: "Ada", Src: "/a.png", Size: size})
		mustContain(t, h, `width="`+px+`"`)
		mustContain(t, h, `height="`+px+`"`)
		mustContain(t, h, `loading="lazy"`)
	}
}
