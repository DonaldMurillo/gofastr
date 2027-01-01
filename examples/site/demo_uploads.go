package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/upload"
)

const (
	demoUploadDirectPath    = "/__gallery/demo-upload"
	demoUploadPresignPath   = "/__gallery/demo-upload/presign"
	demoUploadPutPrefix     = "/__gallery/demo-upload/put/"
	demoUploadChunkedPath   = "/__gallery/demo-upload/chunked"
	demoUploadAvatarImgPath = "/__gallery/demo-avatar.png"
	demoUploadCoverImgPath  = "/__gallery/demo-cover.png"
)

var (
	demoSampleOnce sync.Once
	demoAvatarPNG  []byte
	demoCoverPNG   []byte
)

// demoDiscardStorage validates storage keys and drains uploads without
// retaining unbounded payload bytes in process RAM.
type demoDiscardStorage struct {
	maxBytes int64
}

func (s demoDiscardStorage) validateKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return upload.ErrInvalidKey
	}
	for _, seg := range strings.Split(key, "/") {
		if err := upload.CheckKeySegment(seg); err != nil {
			return upload.ErrInvalidKey
		}
	}
	return nil
}

func (s demoDiscardStorage) Save(_ context.Context, key string, r io.Reader) error {
	if err := s.validateKey(key); err != nil {
		return err
	}
	n, err := io.Copy(io.Discard, io.LimitReader(r, s.maxBytes+1))
	if err != nil {
		return err
	}
	if n > s.maxBytes {
		return errors.New("demo upload exceeds limit")
	}
	return nil
}

func (s demoDiscardStorage) Get(_ context.Context, _ string) (io.ReadCloser, error) {
	return nil, errors.New("demo storage does not persist files")
}

func (s demoDiscardStorage) Delete(_ context.Context, _ string) error         { return nil }
func (s demoDiscardStorage) Exists(_ context.Context, _ string) (bool, error) { return false, nil }

func signDemoPut(secret []byte, key string, exp int64) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%s\x00%d", key, exp)
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyDemoPut(secret []byte, key, sig, expStr string, now time.Time) bool {
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || now.Unix() > exp {
		return false
	}
	want := signDemoPut(secret, key, exp)
	return hmac.Equal([]byte(sig), []byte(want))
}

func buildDemoPNG(w, h int, top, bottom color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		t := float64(y) / float64(max(1, h-1))
		c := color.RGBA{
			R: uint8(float64(top.R)*(1-t) + float64(bottom.R)*t),
			G: uint8(float64(top.G)*(1-t) + float64(bottom.G)*t),
			B: uint8(float64(top.B)*(1-t) + float64(bottom.B)*t),
			A: 255,
		}
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func demoSampleImages() (avatar, cover []byte) {
	demoSampleOnce.Do(func() {
		demoAvatarPNG = buildDemoPNG(128, 128, color.RGBA{37, 99, 235, 255}, color.RGBA{14, 165, 233, 255})
		demoCoverPNG = buildDemoPNG(320, 180, color.RGBA{15, 23, 42, 255}, color.RGBA{37, 99, 235, 255})
	})
	return demoAvatarPNG, demoCoverPNG
}

const demoUploadMaxSizeMB = 4

func mountDemoUploadRoutes(r *router.Router) func() error {
	const demoMaxBytes int64 = demoUploadMaxSizeMB << 20
	store := demoDiscardStorage{maxBytes: demoMaxBytes}
	var presignSecret [32]byte
	_, _ = rand.Read(presignSecret[:])

	direct := upload.Handler(upload.Config{
		MaxSize: demoMaxBytes,
		Storage: store,
	})
	r.Post(demoUploadDirectPath, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Cap request body BEFORE parsing multipart form so unauthenticated requests cannot spill unbounded temp files.
		req.Body = http.MaxBytesReader(w, req.Body, demoMaxBytes+4<<10)
		if err := req.ParseMultipartForm(1 << 20); err != nil {
			if bodylimit.TooLarge(err) {
				http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid multipart upload", http.StatusBadRequest)
			return
		}
		if req.MultipartForm != nil {
			if _, ok := req.MultipartForm.File["file"]; !ok {
				defer func() { _ = req.MultipartForm.RemoveAll() }()
				var count int
				var total int64
				for _, fhs := range req.MultipartForm.File {
					for _, fh := range fhs {
						count++
						total += fh.Size
					}
				}
				if total > demoMaxBytes {
					http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
					return
				}
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "files": count, "bytes": total})
				return
			}
		}
		direct(w, req)
	}))

	presign := upload.PresignHandler(upload.PresignConfig{
		MaxSize:   demoMaxBytes,
		KeyPrefix: "demo",
		Presign: func(_ context.Context, req upload.PresignRequest) (upload.PresignResult, error) {
			exp := time.Now().UTC().Add(5 * time.Minute)
			sig := signDemoPut(presignSecret[:], req.Key, exp.Unix())
			q := url.Values{}
			q.Set("exp", strconv.FormatInt(exp.Unix(), 10))
			q.Set("sig", sig)
			return upload.PresignResult{
				URL:       demoUploadPutPrefix + req.Key + "?" + q.Encode(),
				Key:       req.Key,
				Method:    http.MethodPut,
				ExpiresAt: &exp,
			}, nil
		},
	})
	r.Post(demoUploadPresignPath, presign)
	r.Put(demoUploadPutPrefix+"{key...}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := req.PathValue("key")
		if key == "" || !strings.HasPrefix(key, "demo/") {
			http.Error(w, "invalid key", http.StatusBadRequest)
			return
		}
		if !verifyDemoPut(presignSecret[:], key, req.URL.Query().Get("sig"), req.URL.Query().Get("exp"), time.Now().UTC()) {
			http.Error(w, "invalid or expired upload signature", http.StatusForbidden)
			return
		}
		if err := store.validateKey(key); err != nil {
			http.Error(w, "invalid key", http.StatusBadRequest)
			return
		}
		req.Body = http.MaxBytesReader(w, req.Body, demoMaxBytes)
		n, err := io.Copy(io.Discard, req.Body)
		if err != nil {
			if bodylimit.TooLarge(err) {
				http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "upload read failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "key": key, "size": n})
	}))

	chunked := upload.NewChunkedUploader(upload.ChunkedConfig{
		MaxSize:     demoMaxBytes,
		ChunkSize:   64 << 10,
		MaxSessions: 32,
		SessionTTL:  5 * time.Minute,
		Storage:     store,
	})
	r.Post(demoUploadChunkedPath, chunked)
	r.Get(demoUploadChunkedPath+"/{id}", chunked)
	r.Patch(demoUploadChunkedPath+"/{id}", chunked)
	r.Delete(demoUploadChunkedPath+"/{id}", chunked)
	r.Post(demoUploadChunkedPath+"/{id}/complete", chunked)

	servePNG := func(data []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write(data)
		}
	}
	av, cv := demoSampleImages()
	r.Get(demoUploadAvatarImgPath, servePNG(av))
	r.Get(demoUploadCoverImgPath, servePNG(cv))

	return chunked.Close
}
