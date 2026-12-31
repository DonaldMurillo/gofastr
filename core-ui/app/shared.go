package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// SharedPage says what a [Shared] screen shows, so its host knows when a copy is out of date.
type SharedPage struct {
	// Entities are the entities whose CRUD writes drop the copies, Tags the names BustPages drops them by.
	Entities, Tags []string
	// Query lists the query parameters the render sees. Each set of values is a copy of its own.
	Query []string
	// MaxAge bounds how long a copy nothing dropped is kept. Zero is [DefaultSharedMaxAge]. One set
	// here bounds how long a CDN may keep the page too.
	MaxAge time.Duration

	ownMaxAge bool
}

// DefaultSharedMaxAge is the [SharedPage] MaxAge of a screen that names none.
const DefaultSharedMaxAge = 5 * time.Minute

// Shared renders the screen once, for no visitor, and answers everyone with that copy. It panics on a malformed p.
func Shared(p SharedPage) ScreenOption {
	p.Entities, p.Tags, p.Query = slices.Clone(p.Entities), slices.Clone(p.Tags), slices.Clone(p.Query)
	if p.MaxAge < 0 {
		panic("app: SharedPage.MaxAge is negative")
	}
	if p.ownMaxAge = p.MaxAge > 0; !p.ownMaxAge {
		p.MaxAge = DefaultSharedMaxAge
	}
	for _, name := range slices.Concat(p.Entities, p.Tags) {
		if name == "" || strings.ContainsAny(name, ":, \t\r\n") {
			panic(fmt.Sprintf("app: SharedPage names %q; a name is not empty and holds no colon, comma or space", name))
		}
	}
	if slices.Contains(p.Query, "") {
		panic("app: SharedPage.Query holds an empty parameter name")
	}
	slices.Sort(p.Query)
	p.Query = slices.Compact(p.Query)
	return func(s *Screen) { s.Shared = &p }
}

// EdgeMaxAge is how long a CDN that may keep pages for host may keep this one.
func (p *SharedPage) EdgeMaxAge(host time.Duration) time.Duration {
	if p.ownMaxAge {
		return min(host, p.MaxAge)
	}
	return host
}

func (p *SharedPage) Names() []string { return slices.Concat(p.Entities, p.Tags) }

type pageTagsKey struct{}

type pageTags struct {
	mu   sync.Mutex
	tags []string
}

// TagPage narrows what drops the shared page ctx is rendering: one tagged "posts:42", posts being a
// name its [SharedPage] lists, is dropped by a write to row 42 only. Elsewhere it does nothing.
func TagPage(ctx context.Context, tags ...string) {
	rec, ok := ctx.Value(pageTagsKey{}).(*pageTags)
	if !ok {
		return
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, t := range tags {
		if t != "" && !slices.Contains(rec.tags, t) {
			rec.tags = append(rec.tags, t)
		}
	}
}

// TrackPageTags returns a context [TagPage] records in, and a func that reads the tags.
func TrackPageTags(ctx context.Context) (context.Context, func() []string) {
	rec := &pageTags{}
	return context.WithValue(ctx, pageTagsKey{}, rec), func() []string {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return slices.Clone(rec.tags)
	}
}

// ValidateShared panics when a [Shared] screen has a policy, its own or a group's.
func (r *Router) ValidateShared() {
	for _, pattern := range r.Paths() {
		screen, ok := r.ScreenByPattern(pattern)
		if ok && screen.Shared != nil && len(EffectivePolicies(screen)) > 0 {
			panic(fmt.Sprintf("app: screen %q is app.Shared and has a policy; a shared page answers every visitor alike, so drop one of the two", screen.Path))
		}
	}
}
