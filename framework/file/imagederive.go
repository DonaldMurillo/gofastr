package file

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/upload"
)

// DerivedVariant is one stored rendition of an uploaded image.
type DerivedVariant struct {
	// StorageRef is the literal storage key; escape each segment for a URL.
	StorageRef string `json:"storage_ref"`

	// MIME is the rendition's content type (e.g. "image/webp").
	MIME string `json:"mime"`

	// Width and Height are the rendition's pixel dimensions.
	Width  int `json:"width"`
	Height int `json:"height"`
}

// VariantStorageRefs returns the storage_ref of every rendition in a stored
// <field>_variants value; ok is false when raw is not a JSON array.
func VariantStorageRefs(raw []byte) (refs []string, ok bool) {
	var vs []struct {
		StorageRef string `json:"storage_ref"`
	}
	if err := json.Unmarshal(raw, &vs); err != nil || vs == nil {
		return nil, false
	}
	for _, v := range vs {
		if v.StorageRef != "" {
			refs = append(refs, v.StorageRef)
		}
	}
	return refs, true
}

// IsExternalURL reports whether s is an absolute http(s) URL with a host.
func IsExternalURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

// ImageDerivatives holds an uploaded image's renditions and placeholders.
type ImageDerivatives struct {
	// Variants are the stored renditions, ascending by width.
	Variants []DerivedVariant `json:"variants,omitempty"`

	// BlurHash is a short base83 placeholder string.
	BlurHash string `json:"blurhash,omitempty"`

	// Placeholder is an inline raster data: URL (an LQIP).
	Placeholder string `json:"placeholder,omitempty"`
}

// Validate holds derived references to FileField.Validate's rules.
func (d *ImageDerivatives) Validate() error {
	if d == nil {
		return nil
	}
	for i := range d.Variants {
		if err := validateDerivedVariant(i, &d.Variants[i]); err != nil {
			return err
		}
	}
	if len(d.Placeholder) > MaxFileFieldStringBytes {
		return fmt.Errorf("%w: placeholder is %d bytes (max %d)",
			ErrFileFieldOversize, len(d.Placeholder), MaxFileFieldStringBytes)
	}
	if len(d.BlurHash) > MaxFileFieldStringBytes {
		return fmt.Errorf("%w: blurhash is %d bytes (max %d)",
			ErrFileFieldOversize, len(d.BlurHash), MaxFileFieldStringBytes)
	}
	if idx := indexControlByte(d.BlurHash); idx >= 0 {
		return fmt.Errorf("%w: blurhash contains %#x at offset %d",
			ErrFileFieldControlBytes, d.BlurHash[idx], idx)
	}
	if r, off := indexForgedRune(d.BlurHash); off >= 0 {
		return fmt.Errorf("%w: blurhash contains invisible or bidi rune U+%04X at offset %d",
			ErrFileFieldControlBytes, r, off)
	}
	if d.Placeholder != "" && !urlsafe.InlineRaster(d.Placeholder) {
		return fmt.Errorf("%w: placeholder is not an inline raster image", ErrFileFieldURLScheme)
	}
	return nil
}

func validateDerivedVariant(i int, v *DerivedVariant) error {
	if err := validateVariantRef(i, v.StorageRef); err != nil {
		return err
	}
	if err := validateVariantMIME(i, v.MIME); err != nil {
		return err
	}
	if v.Width < 0 || v.Height < 0 {
		return fmt.Errorf("%w: variant %d is %dx%d", ErrFileFieldSize, i, v.Width, v.Height)
	}
	return nil
}

func validateVariantRef(i int, ref string) error {
	if len(ref) > MaxFileFieldStringBytes {
		return fmt.Errorf("%w: variant %d storage_ref is %d bytes (max %d)",
			ErrFileFieldOversize, i, len(ref), MaxFileFieldStringBytes)
	}
	if isUnsafeURLScheme(ref) {
		return fmt.Errorf("%w: variant %d storage_ref %q", ErrFileFieldURLScheme, i, ref)
	}
	if hasTraversal(ref) {
		return fmt.Errorf("%w: variant %d storage_ref %q", ErrFileFieldTraversal, i, ref)
	}
	if idx := indexControlByte(ref); idx >= 0 {
		return fmt.Errorf("%w: variant %d storage_ref contains %#x at offset %d",
			ErrFileFieldControlBytes, i, ref[idx], idx)
	}
	if r, off := indexForgedRune(ref); off >= 0 {
		return fmt.Errorf("%w: variant %d storage_ref contains invisible or bidi rune U+%04X at offset %d",
			ErrFileFieldControlBytes, i, r, off)
	}
	return nil
}

func validateVariantMIME(i int, mime string) error {
	if len(mime) > MaxFileFieldStringBytes {
		return fmt.Errorf("%w: variant %d mime is %d bytes (max %d)",
			ErrFileFieldOversize, i, len(mime), MaxFileFieldStringBytes)
	}
	if r, off := indexForgedRune(mime); off >= 0 {
		return fmt.Errorf("%w: variant %d mime contains invisible or bidi rune U+%04X at offset %d",
			ErrFileFieldControlBytes, i, r, off)
	}
	if idx := indexControlByte(mime); idx >= 0 {
		return fmt.Errorf("%w: variant %d mime contains %#x at offset %d",
			ErrFileFieldControlBytes, i, mime[idx], idx)
	}
	if mime != "" && !isSafeMIMEString(mime) {
		return fmt.Errorf("%w: variant %d mime %q", ErrFileFieldMimeUnsafe, i, mime)
	}
	return nil
}

// ImageDeriver turns uploaded image bytes into stored renditions and
// placeholders; framework/imagefield implements it.
type ImageDeriver interface {
	// DeriveImage runs after content sniffing. Renditions must be written
	// through store, keyed from primaryRef.
	DeriveImage(ctx context.Context, store upload.Storage, data []byte, primaryRef string) (*ImageDerivatives, error)
}

// ProcessOption configures ProcessFileField.
type ProcessOption func(*processConfig)

type processConfig struct {
	deriver       ImageDeriver
	stripMetadata bool
	allow         []string
}

// ImageTypes are the raster types an image field takes: PNG, JPEG, GIF
// and WebP.
var ImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// AllowTypes refuses an upload whose sniffed type is not one of mimes, with
// ErrFileFieldType, before anything is saved.
func AllowTypes(mimes ...string) ProcessOption {
	return func(c *processConfig) { c.allow = mimes }
}

// WithImageDeriver runs deriver over the upload and sets FileField.Image; a
// derive failure fails the upload.
func WithImageDeriver(deriver ImageDeriver) ProcessOption {
	return func(c *processConfig) { c.deriver = deriver }
}
