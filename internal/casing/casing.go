// Package casing converts column names between snake_case and camelCase JSON keys, with bounded caches, and capitalizes a word.
package casing

import (
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const maxCacheSize = 4096

// cache memoizes one conversion, at most maxCacheSize entries, dropping one entry when full.
type cache struct {
	mu      sync.RWMutex
	m       map[string]string
	convert func(string) string
}

func (c *cache) get(s string) string {
	if s == "" {
		return s
	}
	c.mu.RLock()
	v, ok := c.m[s]
	c.mu.RUnlock()
	if ok {
		return v
	}
	result := c.convert(s)
	c.mu.Lock()
	if len(c.m) >= maxCacheSize {
		for k := range c.m {
			delete(c.m, k)
			break
		}
	}
	c.m[s] = result
	c.mu.Unlock()
	return result
}

func (c *cache) len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.m)
}

func (c *cache) reset() {
	c.mu.Lock()
	c.m = make(map[string]string)
	c.mu.Unlock()
}

var (
	camelCache = &cache{m: make(map[string]string), convert: camel}
	snakeCache = &cache{m: make(map[string]string), convert: snake}
)

// ToCamel converts snake_case to camelCase ("author_id" to "authorId").
func ToCamel(s string) string { return camelCache.get(s) }

// ToSnake converts camelCase to snake_case ("authorId" to "author_id").
func ToSnake(s string) string { return snakeCache.get(s) }

// UpperFirst returns s with its first letter, of any alphabet, capitalized.
func UpperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToTitle(r)) + s[size:]
}

func camel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if p := parts[i]; p != "" && p[0] >= 'a' && p[0] <= 'z' {
			parts[i] = string(p[0]-'a'+'A') + p[1:]
		}
	}
	return strings.Join(parts, "")
}

func snake(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteRune('_')
			}
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// MapToCamel returns m with every key through ToCamel.
func MapToCamel(m map[string]any) map[string]any {
	result := make(map[string]any, len(m))
	for k, v := range m {
		result[ToCamel(k)] = v
	}
	return result
}

// MapToSnake returns m with every key through ToSnake.
func MapToSnake(m map[string]any) map[string]any {
	result := make(map[string]any, len(m))
	for k, v := range m {
		result[ToSnake(k)] = v
	}
	return result
}
