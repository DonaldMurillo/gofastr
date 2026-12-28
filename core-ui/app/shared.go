package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// SharedPage says what a [Shared] screen shows, so its host knows when a kept copy is out of date.
type SharedPage struct {
	// Entities names the entities whose rows the screen shows. A CRUD write to one drops its copies.
	Entities []string
	// Tags names what else the screen shows, dropped by the host's own bust call.
	Tags []string
	// Query lists the query parameters the screen reads. Each set of values is a copy of its own, and
	// the render sees no other parameter.
	Query []string
	// MaxAge bounds how long a server answers with a copy nothing has dropped. Zero is
	// [DefaultSharedMaxAge].
	MaxAge time.Duration
}

// DefaultSharedMaxAge is the [SharedPage] MaxAge of a screen that names none.
const DefaultSharedMaxAge = 5 * time.Minute

// Shared renders the screen once for no visitor in particular and answers everyone with that copy,
// signed in or not: its Load and Render see no user, session, cookie or CSRF token. It panics on a
// malformed p, and the host refuses to mount a shared screen that has a policy.
func Shared(p SharedPage) ScreenOption {
	p.Entities, p.Tags, p.Query = slices.Clone(p.Entities), slices.Clone(p.Tags), slices.Clone(p.Query)
	if p.MaxAge < 0 {
		panic("app: SharedPage.MaxAge is negative")
	}
	if p.MaxAge == 0 {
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

// Names returns p's Entities and Tags.
func (p *SharedPage) Names() []string { return slices.Concat(p.Entities, p.Tags) }

type pageTagsKey struct{}

type pageTags struct {
	mu   sync.Mutex
	tags []string
}

// TagPage narrows what drops the shared page ctx is rendering: a page tagged "posts:42" is dropped
// by a write to row 42 of posts, and no longer by a write to another row. The part before the colon
// is a name the screen's [SharedPage] lists. On any other page it does nothing.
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

// TrackPageTags returns a context whose render can call [TagPage], and a func that reads the tags
// it recorded.
func TrackPageTags(ctx context.Context) (context.Context, func() []string) {
	rec := &pageTags{}
	return context.WithValue(ctx, pageTagsKey{}, rec), func() []string {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return slices.Clone(rec.tags)
	}
}

// ValidateShared panics when a [Shared] screen has a policy, its own or a group's: a policy decides
// per visitor, and a shared page is one answer for all of them.
func (r *Router) ValidateShared() {
	for _, pattern := range r.Paths() {
		screen, ok := r.ScreenByPattern(pattern)
		if ok && screen.Shared != nil && len(EffectivePolicies(screen)) > 0 {
			panic(fmt.Sprintf("app: screen %q is app.Shared and has a policy; a shared page answers every visitor alike, so drop one of the two", screen.Path))
		}
	}
}
