//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package widget

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/compute"
)

func TestServeComputeFSDiskFIFODoesNotBlock(t *testing.T) {
	root := t.TempDir()
	subDir := filepath.Join(root, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "direct.pipe"), 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(subDir, "sub.pipe"), 0o600); err != nil {
		t.Skipf("mkfifo sub unavailable: %v", err)
	}

	directName := "fifo-direct-" + strconv.FormatUint(computeDirFSTestSeq.Add(1), 10)
	compute.RegisterFS(directName, os.DirFS(root))

	subFS, err := fs.Sub(os.DirFS(root), "sub")
	if err != nil {
		t.Fatalf("fs.Sub: %v", err)
	}
	subName := "fifo-sub-" + strconv.FormatUint(computeDirFSTestSeq.Add(1), 10)
	compute.RegisterFS(subName, subFS)

	for _, urlPath := range []string{
		"/__gofastr/compute/" + directName + "/direct.pipe",
		"/__gofastr/compute/" + subName + "/sub.pipe",
	} {
		assertComputeNotBlocked404(t, urlPath)
	}

	// Replacing the registered subdirectory itself with a FIFO must also answer 404 without blocking.
	if err := os.RemoveAll(subDir); err != nil {
		t.Fatalf("remove subDir: %v", err)
	}
	if err := syscall.Mkfifo(subDir, 0o600); err != nil {
		t.Fatalf("mkfifo replaced subDir: %v", err)
	}
	assertComputeNotBlocked404(t, "/__gofastr/compute/"+subName+"/config.json")
}

func assertComputeNotBlocked404(t *testing.T, urlPath string) {
	t.Helper()
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		ServeComputeAsset(rec, httptest.NewRequest(http.MethodGet, urlPath, nil))
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusNotFound {
			t.Fatalf("%s: status=%d, want 404", urlPath, code)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: blocked opening real disk FIFO", urlPath)
	}
}
