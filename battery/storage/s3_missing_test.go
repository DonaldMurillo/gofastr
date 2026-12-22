package storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/upload"
)

// scriptedS3 answers GetObject with getErr and HeadObject with the rest.
type scriptedS3 struct {
	S3Client
	getErr, headErr error
	exists          bool
	heads           int
}

func (c *scriptedS3) GetObject(context.Context, string, string) (io.ReadCloser, error) {
	return nil, c.getErr
}

func (c *scriptedS3) HeadObject(context.Context, string, string) (bool, error) {
	c.heads++
	return c.exists, c.headErr
}

// A client that returns its SDK's own error for a missing object, as the
// S3Client interface allows, still serves it as a 404; an object that
// exists, or whose check fails, keeps the client's error and the 500.
func TestS3MissingObjectIsNotFound(t *testing.T) {
	sdkErr := errors.New("NoSuchKey: the specified key does not exist")
	outage := errors.New("503 slow down")
	for _, tc := range []struct {
		name     string
		client   *scriptedS3
		status   int
		notFound bool
		heads    int
	}{
		{"missing", &scriptedS3{getErr: sdkErr}, http.StatusNotFound, true, 1},
		{"missing and wrapped by the client", &scriptedS3{getErr: errors.Join(upload.ErrNotFound, sdkErr)}, http.StatusNotFound, true, 0},
		{"present but unreadable", &scriptedS3{getErr: sdkErr, exists: true}, http.StatusInternalServerError, false, 1},
		{"check fails", &scriptedS3{getErr: sdkErr, headErr: outage}, http.StatusInternalServerError, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewS3Storage("bucket", "us-east-1", WithS3Client(tc.client))
			_, err := s.Get(context.Background(), "a.png")
			if errors.Is(err, upload.ErrNotFound) != tc.notFound || !errors.Is(err, sdkErr) {
				t.Errorf("Get = %v; want the client's error, not found %v", err, tc.notFound)
			}
			if tc.client.heads != tc.heads {
				t.Errorf("HeadObject ran %d times, want %d", tc.client.heads, tc.heads)
			}
			rec := httptest.NewRecorder()
			upload.ServeHandler(s)(rec, httptest.NewRequest(http.MethodGet, "/a.png", nil))
			if rec.Code != tc.status {
				t.Errorf("GET a.png = %d, want %d", rec.Code, tc.status)
			}
		})
	}
}
