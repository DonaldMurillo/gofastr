package cache

import (
	"context"
	"time"

	standalone "github.com/DonaldMurillo/gofastr/core/cache"
)

type (
	Cache       = standalone.Cache
	Loader      = standalone.Loader
	Item        = standalone.Item
	Option      = standalone.Option
	MemoryCache = standalone.MemoryCache
	RedisCache  = standalone.RedisCache
	RedisClient = standalone.RedisClient
	KeyScanner  = standalone.KeyScanner
)

var ErrCacheMiss = standalone.ErrCacheMiss

// NewMemoryCache creates an in-process cache. Close it or register it with NewBattery.
func NewMemoryCache(opts ...Option) *MemoryCache { return standalone.NewMemoryCache(opts...) }

// NewRedisCache creates a Redis-backed cache.
func NewRedisCache(client RedisClient, opts ...Option) *RedisCache {
	return standalone.NewRedisCache(client, opts...)
}

// GetOrSet fills dest from the cache, sharing a load on concurrent misses.
func GetOrSet(ctx context.Context, c Cache, key string, ttl time.Duration, dest any, loader Loader) error {
	return standalone.GetOrSet(ctx, c, key, ttl, dest, loader)
}

// WithTTL sets the default entry lifetime.
func WithTTL(d time.Duration) Option { return standalone.WithTTL(d) }

// WithPrefix sets the key prefix.
func WithPrefix(p string) Option { return standalone.WithPrefix(p) }

// WithCleanupInterval sets the MemoryCache cleanup interval.
func WithCleanupInterval(d time.Duration) Option { return standalone.WithCleanupInterval(d) }

// WithMaxEntries bounds the number of live entries in a MemoryCache.
func WithMaxEntries(n int) Option { return standalone.WithMaxEntries(n) }
