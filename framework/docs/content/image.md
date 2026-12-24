# Image processing (`framework/image`)

`framework/image` provides pure-Go image decoding, EXIF orientation normalization, resizing, format conversion (JPEG, PNG, WebP), and placeholder generation — zero CGO and zero external binaries like ImageMagick.

## Quickstart

```go
import "github.com/DonaldMurillo/gofastr/framework/image"

img, err := image.Decode(r)
if err != nil {
	return err
}

// AutoOrient turns a phone photo upright; FitInside keeps its proportions.
thumb, err := img.AutoOrient().Resize(400, 400, image.WithFit(image.FitInside)).JPEG(image.JPEGOptions{Quality: 85}).Bytes()
```

Generate a branded gradient placeholder (useful with `image.AppIcons` + `uihost.WithAppIcons` before you have a logo):

```go
placeholder, err := image.NewGradient(512, 512, "#4338CA", "#0E7C86")
if err != nil {
	return err
}
pngBytes, err := placeholder.PNG().Bytes()
```

## Operations

- **Decode & normalize:** reads JPEG, PNG, GIF, and WebP. `Decode` reads a JPEG's EXIF orientation but leaves the pixels as stored; `AutoOrient` turns them. Call it before you resize or encode: re-encoding strips EXIF metadata (including GPS coordinates), so a viewer can no longer turn the picture itself.
- **Resize:** `Resize(width, height)` stretches the image to exactly that size. `image.WithFit(image.FitInside)` keeps its proportions inside the box, and `image.FitOutside` keeps them and covers the box, so one side can be longer. A width or height of 0 is worked out from the other. `image.WithoutEnlargement()` leaves an image alone that would grow.
- **Encode:** `.JPEG(image.JPEGOptions{Quality: 85})`, `.PNG()`, and WebP output to `[]byte` or an `io.Writer`.

## Safety limits (image bombs)

Decoding untrusted user uploads is a classic memory-exhaustion vector (a tiny compressed PNG that expands to a 50,000 × 50,000 pixel bitmap). `framework/image` enforces bounds **before** allocating pixel buffers:
- Checks `image.DecodeConfig` dimensions first and refuses images over the total pixel count (`image.Config.MaxPixels`, `DefaultMaxPixels` 64 MP when zero).
- Caps input byte reads at `image.Config.MaxSourceBytes` (`DefaultMaxSourceBytes`, 64 MiB by default) across `Decode`, `DecodeWithConfig`, `DecodeBytes`, `DecodeBytesWithConfig`, `Open`, and `OpenFS`, returning `ErrSourceTooLarge` before buffering or decoding oversized payloads.
- Strips EXIF/ICC/comment metadata on output so user photos never leak camera location or embed polyglot payloads.

## Using with uploads and icons

- Pair `framework/image` with `schema.Image` hooks or a background `battery/queue` job to generate thumbnails and responsive variants after upload (see [Uploads](uploads.md)).
- `image.AppIcons(logoBytes)` (or `image.DeriveAppIcons(logoBytes)`) derives 32/180/192/512px PNGs from one source image to pass to `uihost.WithAppIcons`, keeping `framework/image` opt-in for apps that want icon derivation (see [SEO](seo.md)).

## Upload pipeline (`framework/imagefield`)

`framework.WithImagePipeline` runs a deriver on every `schema.Image` upload under auto-CRUD. It needs `framework.WithFileStorage`. `imagefield.MustNew` builds the deriver from an `imagefield.Config` and panics on a config that derives nothing:

```go
import (
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/imagefield"
)

app := framework.NewApp(
	framework.WithFileStorage(store),
	framework.WithImagePipeline(imagefield.MustNew(imagefield.Config{
		Variants: []image.Variant{
			{Width: 480, Format: image.FormatWebP},
			{Width: 1200, Format: image.FormatWebP},
		},
		BlurHashX: 4, BlurHashY: 3,
	})),
)
```

`imagefield.Config` fields: `Variants`, `BlurHashX`/`BlurHashY` (both 1..9, or both 0 for none), `Placeholder` (a `*image.PlaceholderOptions`), `RejectAnimated`, `AllowUpscale`, and `MaxPixels` (overrides the decode pixel cap, `image.DefaultMaxPixels`, 64 MP).

The derived values go to sibling columns you declare on the entity. A sibling the entity does not declare is skipped. `crud.DerivedColumns(field)` returns their names:

| Column | Type | Holds |
|---|---|---|
| `<field>_blurhash` | `schema.String` | the BlurHash string |
| `<field>_placeholder` | `schema.String` | a small JPEG `data:` URL |
| `<field>_variants` | `schema.JSON` | `[{"storage_ref","mime","width","height"}]`, ascending by width |

`framework.WithImagePipelineFor(entity, field, d)` overrides the app-wide deriver for one field. A nil `d` opts that field out.

To render, turn the BlurHash into a placeholder with `image.BlurHashDataURL(hash, image.BlurHashRenderConfig{})` and pass it with the variants to `ui.PipelineImage` (`PipelineImageConfig.Placeholder`, `Sources`, `Fallback`).

Never hand-roll resize and encode in an upload handler.

## Common mistakes

- **Decoding raw `multipart.File` directly with stdlib `image.Decode`:** stdlib does not enforce pixel-dimension ceilings or apply JPEG EXIF orientation, leaving you exposed to decompression bombs and sideways phone photos.
- **Re-serving original user JPEGs without stripping EXIF:** leaks GPS coordinates and device metadata. Re-encode through `framework/image` for public avatars and photos.
- **Generating 6 thumbnail sizes synchronously in the upload handler:** resize the primary preview inline if small, and move heavier variant matrices to `battery/queue`.
- **Expecting SVG rasterization:** `framework/image` handles raster formats only; SVG uploads are rejected by `schema.Image` by default for XSS safety.
