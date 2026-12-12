package upload

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
)

func multipartBodyWithPartContentType(t *testing.T, filename, partContentType string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
	hdr.Set("Content-Type", partContentType)
	part, err := w.CreatePart(hdr)
	if err != nil {
		t.Fatalf("CreatePart: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("part.Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func TestUploadHandler_MetadataMimeTypeUsesDetectedContent_NotPartHeaderDangerous(t *testing.T) {
	dir := tmpDir(t)
	handler := Handler(Config{Storage: newTestLocalStorage(t, dir)})

	body, contentType := multipartBodyWithPartContentType(t, "note.txt", "image/png", []byte("plain text body"))
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var meta Metadata
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if meta.MimeType != "text/plain; charset=utf-8" {
		t.Fatalf("SECURITY: [upload] metadata mimeType trusted multipart header %q, want detected text/plain; charset=utf-8. Attack: MIME spoofing through stored upload metadata.", meta.MimeType)
	}
}

func TestUploadHandler_MetadataMimeTypeUsesDetectedContent_NotPartHeaderBenign(t *testing.T) {
	dir := tmpDir(t)
	handler := Handler(Config{Storage: newTestLocalStorage(t, dir)})

	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	body, contentType := multipartBodyWithPartContentType(t, "image.png", "text/plain", png)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var meta Metadata
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatalf("decode metadata: %v", err)
	}
	if meta.MimeType != "image/png" {
		t.Fatalf("SECURITY: [upload] metadata mimeType trusted multipart header %q, want detected image/png. Attack: safe content mislabeled through attacker-controlled upload metadata.", meta.MimeType)
	}
}

func TestUploadHandlerSanitizesDisplayName(t *testing.T) {
	handler := Handler(Config{Storage: newTestLocalStorage(t, tmpDir(t))})
	for name, want := range map[string]string{
		"café.txt":         "café.txt",
		"report\u202e.txt": "report.txt",
		strings.Repeat("é", MaxFilenameBytes) + ".txt": strings.Repeat("é", (MaxFilenameBytes-len(".txt"))/2) + ".txt",
	} {
		body, contentType := multipartBodyWithPartContentType(t, name, "text/plain", []byte("hello"))
		req := httptest.NewRequest(http.MethodPost, "/upload", body)
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var meta Metadata
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &meta) != nil {
			t.Fatalf("upload failed: %d %s", rec.Code, rec.Body.String())
		}
		if meta.OriginalName != want {
			t.Errorf("display name = %q, want %q", meta.OriginalName, want)
		}
	}
}
