// Command packembed builds deterministic .gz and .tar.gz archives for //go:embed.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	out := flag.String("out", "", "output .gz or .tar.gz path")
	flag.Parse()
	if err := run(*out, flag.Args()); err != nil {
		fmt.Fprintf(os.Stderr, "packembed: %v\n", err)
		os.Exit(1)
	}
}

func run(out string, patterns []string) error {
	if out == "" || len(patterns) == 0 {
		return errors.New("usage: packembed -out <file.gz|file.tar.gz> <pattern...>")
	}
	files, err := expandPatterns(patterns)
	if err != nil {
		return err
	}
	var data []byte
	if strings.HasSuffix(out, ".tar.gz") {
		data, err = packTarGZ(files)
	} else {
		if len(files) != 1 {
			return fmt.Errorf("gzip output %s requires exactly 1 input file, matched %d", out, len(files))
		}
		data, err = packGzip(files[0])
	}
	if err != nil {
		return err
	}
	return writeFile(out, data)
}

func expandPatterns(patterns []string) ([]string, error) {
	seen := make(map[string]struct{}, len(patterns))
	var out []string
	for _, pat := range patterns {
		var err error
		out, err = expandPattern(pat, seen, out)
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(out)
	return out, nil
}

func expandPattern(pat string, seen map[string]struct{}, out []string) ([]string, error) {
	matches, err := filepath.Glob(filepath.FromSlash(pat))
	if err != nil {
		return nil, fmt.Errorf("glob %q: %w", pat, err)
	}
	added := 0
	for _, m := range matches {
		rel, err := cleanRel(m)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(filepath.FromSlash(rel))
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			continue
		}
		added++
		if _, ok := seen[rel]; !ok {
			seen[rel] = struct{}{}
			out = append(out, rel)
		}
	}
	if added == 0 {
		return nil, fmt.Errorf("pattern %q matched no files", pat)
	}
	return out, nil
}

func cleanRel(p string) (string, error) {
	clean := filepath.ToSlash(filepath.Clean(p))
	if !filepath.IsLocal(p) || clean == "." {
		return "", fmt.Errorf("input path %q escapes working directory", p)
	}
	return clean, nil
}

func packGzip(rel string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(raw); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func packTarGZ(files []string) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, rel := range files {
		if err := addTarFile(tw, rel); err != nil {
			_ = tw.Close()
			_ = zw.Close()
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func addTarFile(tw *tar.Writer, rel string) error {
	raw, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		return err
	}
	hdr := &tar.Header{
		Name:     rel,
		Mode:     0o644,
		Size:     int64(len(raw)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = tw.Write(raw)
	return err
}

func writeFile(out string, data []byte) error {
	rel, err := cleanRel(out)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.FromSlash(rel), data, 0o644) //gofastr:allow(worldreadable) checked-in go:generate archive, not runtime state or secrets
}
