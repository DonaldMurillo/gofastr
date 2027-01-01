package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"sync"

	"github.com/DonaldMurillo/gofastr/battery/storage"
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

func mountDemoUploadRoutes(r *router.Router) func() error {
	store := storage.NewMemoryStorage()
	const demoMaxBytes int64 = 10 << 20

	direct := upload.Handler(upload.Config{
		MaxSize: demoMaxBytes,
		Storage: store,
	})
	r.Post(demoUploadDirectPath, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Accept both direct single-file ("file") and multipart form progress demos.
		if err := req.ParseMultipartForm(1 << 20); err == nil && req.MultipartForm != nil {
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
				w.Header().Set("Content-Type", "application/json")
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
			return upload.PresignResult{
				URL:    demoUploadPutPrefix + req.Key,
				Key:    req.Key,
				Method: http.MethodPut,
			}, nil
		},
	})
	r.Post(demoUploadPresignPath, presign)
	r.Put(demoUploadPutPrefix+"{key...}", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.Body = http.MaxBytesReader(w, req.Body, demoMaxBytes)
		key := req.PathValue("key")
		if key == "" {
			http.Error(w, "missing key", http.StatusBadRequest)
			return
		}
		data, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
			return
		}
		if err := store.Save(req.Context(), key, bytes.NewReader(data)); err != nil {
			http.Error(w, "store error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "key": key, "size": len(data)})
	}))

	chunked := upload.NewChunkedUploader(upload.ChunkedConfig{
		MaxSize:   demoMaxBytes,
		ChunkSize: 64 << 10,
		Storage:   store,
	})
	r.Post(demoUploadChunkedPath, chunked)
	r.Get(demoUploadChunkedPath+"/{id}", chunked)
	r.Patch(demoUploadChunkedPath+"/{id}", chunked)
	r.Delete(demoUploadChunkedPath+"/{id}", chunked)
	r.Post(demoUploadChunkedPath+"/{id}/complete", chunked)

	servePNG := func(data []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write(data)
		}
	}
	av, cv := demoSampleImages()
	r.Get(demoUploadAvatarImgPath, servePNG(av))
	r.Get(demoUploadCoverImgPath, servePNG(cv))

	return chunked.Close
}
