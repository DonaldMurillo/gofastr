// Package canvaspng draws a canvas.Config as a PNG in Go, with no browser and
// no cgo: for an email, a chat message, a link preview or a report.
package canvaspng

import (
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"reflect"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

const maxPixels = 16777216

// maxResized is the most pixels an image is resized to.
const maxResized = 4 * maxPixels

const maxImageSide, maxImage = 65535, 1 << 28

// Options say what a picture takes from the page it is not on.
type Options struct {
	// Theme gives color tokens their values. The zero Theme is theme.Default.
	Theme style.Theme
	// Dark uses the theme's dark colors.
	Dark bool
	// Scale is how many pixels one CSS pixel gets each way. 0 is 1.
	Scale float64
	// Background is painted behind the drawing. "" is the theme's background,
	// and "transparent" leaves it clear.
	Background canvas.Color
	// Fonts are the files text is drawn with.
	Fonts []Font
	// Image returns the image behind the src of a DrawImage.
	Image func(src string) (image.Image, error)
}

// Encode writes the drawing as a PNG. It returns an error for anything it
// cannot draw as the browser would, and panics as canvas.Render does. HTML
// from Place and Link is left out.
func Encode(w io.Writer, cfg canvas.Config, opts Options) error {
	img, err := Render(cfg, opts)
	if err != nil {
		return err
	}
	return png.Encode(w, img)
}

// Render is Encode for a caller that wants the pixels.
func Render(cfg canvas.Config, opts Options) (*image.RGBA, error) {
	if opts.Scale == 0 {
		opts.Scale = 1
	}
	if reflect.ValueOf(opts.Theme).IsZero() {
		opts.Theme = theme.Default()
	}
	if opts.Background == "" {
		opts.Background = canvas.Background
	}
	calls := canvas.Record(cfg)
	w, h := math.Floor(float64(cfg.Width)*opts.Scale), math.Floor(float64(cfg.Height)*opts.Scale)
	if !(w >= 1 && h >= 1 && w*h <= maxPixels) {
		return nil, fmt.Errorf("canvaspng: Scale %v makes %d×%d a picture of %v×%v pixels: the limit is %d", opts.Scale, cfg.Width, cfg.Height, w, h, maxPixels)
	}
	p := &painter{
		out:    image.NewRGBA(image.Rect(0, 0, int(w), int(h))),
		scale:  opts.Scale,
		base:   matrix{w / float64(cfg.Width), 0, 0, h / float64(cfg.Height), 0, 0},
		tokens: tokensOf(opts.Theme, opts.Dark),
		faces:  faces{fonts: opts.Fonts},
		image:  opts.Image,
		images: map[canvas.ImageURL]image.Image{},
	}
	background, err := p.tokens.color(opts.Background)
	if err != nil {
		return nil, err
	}
	p.state = state{
		m: p.base, fill: solid{3: 1}, stroke: solid{3: 1}, alpha: 1,
		composite: canvas.SourceOver, pen: pen{width: 1, miter: 10, cap: canvas.ButtCap, join: canvas.MiterJoin},
		font: canvas.Font{Size: 10, Family: "sans-serif"}, align: canvas.AlignStart, baseline: canvas.AlphabeticBaseline,
	}
	first := p.state
	for _, c := range calls {
		do, ok := does[c.Name]
		if !ok {
			return nil, fmt.Errorf("canvaspng: cannot draw %s", c.Name)
		}
		if err := do(p, newArgs(c)); err != nil {
			return nil, err
		}
	}
	if err := p.writeLabels(first); err != nil {
		return nil, err
	}
	under(p.out, premultiply(background))
	return p.out, nil
}

func (p *painter) picture(src canvas.ImageURL) (image.Image, error) {
	if img := p.images[src]; img != nil {
		return img, nil
	}
	if p.image == nil {
		return nil, fmt.Errorf("canvaspng: the drawing uses the image %q: set Options.Image", src)
	}
	img, err := p.image(string(src))
	if err == nil && img == nil {
		err = errors.New("Options.Image returned no image")
	}
	if err == nil {
		if size := img.Bounds().Size(); max(size.X, size.Y) > maxImageSide || size.X*size.Y > maxImage {
			err = fmt.Errorf("%d×%d pixels: the limit is %d on a side and %d in all", size.X, size.Y, maxImageSide, maxImage)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("canvaspng: image %q: %w", src, err)
	}
	p.images[src] = img
	return img, nil
}
