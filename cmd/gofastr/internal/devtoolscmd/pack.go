package devtoolscmd

import (
	"bytes"
	"fmt"
	stdimage "image"
	"image/draw"
	"image/png"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/assets/brand"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/image"
	"github.com/DonaldMurillo/gofastr/framework/sdk"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/semver"
)

// runPack implements `gofastr devtools --zip=<file>`.
func runPack(args []string) {
	path, version := "", project.CliVersion()
	_, err := cli.ParseFlags(args, map[string]*string{"--zip": &path, "--version": &version}, nil)
	if err != nil || path == "" {
		cli.UsageFail("Usage: gofastr devtools --zip=<file.zip> [--version=<version>]")
		return
	}
	tag, err := checkPack(path, version)
	if err != nil {
		cli.UsageFail("devtools: %v", err)
		return
	}
	if err := writeZip(path, tag); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
		return
	}
	cli.Success("Packed %s %s into %s", extensionName, tag, path)
}

// checkPack returns version as a release tag, with its leading v.
func checkPack(path, version string) (string, error) {
	if filepath.Ext(path) != ".zip" {
		return "", fmt.Errorf("--zip %s: name a file that ends in .zip", path)
	}
	tag := "v" + strings.TrimPrefix(version, "v")
	if semver.Validate(tag) != nil || numericVersion(tag) == noVersion {
		return "", fmt.Errorf("%q is not a release version, which an extension store needs; add --version=vX.Y.Z", version)
	}
	return tag, nil
}

func writeZip(path, tag string) error {
	files, err := extensionFiles(tag)
	if err != nil {
		return err
	}
	packed := make([]sdk.File, len(files))
	for i, f := range files {
		packed[i] = sdk.File{Path: f.name, Data: f.body}
	}
	body, err := sdk.PackZip("", packed)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, body, atomicfile.Mode(0o644))
}

const (
	storeIcon     = 128
	storeIconTile = 96
)

// iconFiles is the brand's app icon in the sizes a browser shows, and the
// manifest's list of them. The store's icon keeps the margin it asks for.
func iconFiles() ([]file, map[string]string, error) {
	tiles, err := image.DeriveAppIcons(brand.IconPNG(), 16, 32, 48, storeIconTile)
	if err != nil {
		return nil, nil, err
	}
	if tiles[storeIcon], err = withMargin(tiles[storeIconTile], storeIcon); err != nil {
		return nil, nil, err
	}
	var files []file
	names := map[string]string{}
	for _, size := range []int{16, 32, 48, storeIcon} {
		name := fmt.Sprintf("icon-%d.png", size)
		files = append(files, file{name, tiles[size]})
		names[strconv.Itoa(size)] = name
	}
	return files, names, nil
}

func withMargin(tile []byte, size int) ([]byte, error) {
	src, err := png.Decode(bytes.NewReader(tile))
	if err != nil {
		return nil, err
	}
	out := stdimage.NewNRGBA(stdimage.Rect(0, 0, size, size))
	margin := (size - src.Bounds().Dx()) / 2
	draw.Draw(out, src.Bounds().Add(stdimage.Pt(margin, margin)), src, src.Bounds().Min, draw.Src)
	var b bytes.Buffer
	err = png.Encode(&b, out)
	return b.Bytes(), err
}
