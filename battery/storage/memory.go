package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/upload"
)

// FileMeta holds metadata about a stored file.
type FileMeta struct {
	Size       int64
	ModifiedAt time.Time
}

// MemoryStorage implements Storage backed by an in-memory map.
type MemoryStorage struct {
	mu       sync.RWMutex
	files    map[string][]byte
	metadata map[string]FileMeta
}

// NewMemoryStorage creates a new empty MemoryStorage.
func NewMemoryStorage() *MemoryStorage {
	return &MemoryStorage{
		files:    make(map[string][]byte),
		metadata: make(map[string]FileMeta),
	}
}

const maxMemoryFileSize int64 = 50 << 20

// Save stores the contents of r under the given key.
func (ms *MemoryStorage) Save(ctx context.Context, key string, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := (DefaultKeyValidator{}).ValidateKey(key); err != nil {
		return err
	}

	data, err := io.ReadAll(io.LimitReader(r, maxMemoryFileSize+1))
	if err != nil {
		return fmt.Errorf("storage: read content: %w", err)
	}
	if int64(len(data)) > maxMemoryFileSize {
		return fmt.Errorf("storage: file too large (max %d bytes)", maxMemoryFileSize)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()

	ms.files[key] = data
	ms.metadata[key] = FileMeta{
		Size:       int64(len(data)),
		ModifiedAt: time.Now().UTC(),
	}
	return nil
}

// Delete removes the file identified by key.
func (ms *MemoryStorage) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := (DefaultKeyValidator{}).ValidateKey(key); err != nil {
		return err
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()

	delete(ms.files, key)
	delete(ms.metadata, key)
	return nil
}

// Get returns a ReadCloser for the file identified by key.
func (ms *MemoryStorage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := (DefaultKeyValidator{}).ValidateKey(key); err != nil {
		return nil, err
	}
	ms.mu.RLock()
	data, ok := ms.files[key]
	ms.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("%w: %s", upload.ErrNotFound, key)
	}

	return io.NopCloser(bytes.NewReader(data)), nil
}

// GetRange implements [upload.RangeGetter].
func (ms *MemoryStorage) GetRange(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := (DefaultKeyValidator{}).ValidateKey(key); err != nil {
		return nil, err
	}
	ms.mu.RLock()
	data, ok := ms.files[key]
	ms.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("%w: %s", upload.ErrNotFound, key)
	}

	return nopSeekCloser{bytes.NewReader(data)}, nil
}

type nopSeekCloser struct{ *bytes.Reader }

func (nopSeekCloser) Close() error { return nil }

// Exists reports whether a file exists for the given key.
func (ms *MemoryStorage) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := (DefaultKeyValidator{}).ValidateKey(key); err != nil {
		return false, err
	}
	ms.mu.RLock()
	_, ok := ms.files[key]
	ms.mu.RUnlock()
	return ok, nil
}

// CheckDeployShape refuses replicas, which each hold their own files, and
// a host that stops the app, which loses them all.
func (ms *MemoryStorage) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	var out []deploy.Finding
	if shape.Replicated() {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "MemoryStorage keeps uploads in one process, so the other replicas cannot read them.",
			Fix:     "Use NewS3Storage.",
		})
	}
	if shape.ScaleToZero {
		out = append(out, deploy.Finding{
			Refuse:  true,
			Problem: "MemoryStorage loses every upload each time the host stops the idle app.",
			Fix:     "Use NewS3Storage.",
		})
	}
	return out
}
