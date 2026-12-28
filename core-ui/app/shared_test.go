package app

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

type sharedComp struct{}

func (sharedComp) Render() render.HTML { return "ok" }

type sharedParamComp struct{ sharedComp }

func (*sharedParamComp) SetParams(map[string]string) {}

func panicText(fn func()) (text string) {
	defer func() {
		if v := recover(); v != nil {
			text, _ = v.(string)
		}
	}()
	fn()
	return ""
}

func TestSharedRefusesAMalformedPage(t *testing.T) {
	for want, p := range map[string]SharedPage{
		"MaxAge":           {MaxAge: -1},
		`"a:b"`:            {Entities: []string{"a:b"}},
		`"a b"`:            {Tags: []string{"a b"}},
		`""`:               {Tags: []string{""}},
		"SharedPage.Query": {Query: []string{""}},
	} {
		if got := panicText(func() { Shared(p) }); !strings.Contains(got, want) {
			t.Errorf("Shared(%+v) panics with %q, want %s in it", p, got, want)
		}
	}
}

func TestSharedCopiesItsArguments(t *testing.T) {
	names, query := []string{"posts"}, []string{"b", "a", "b"}
	a := NewApp("x")
	a.Register("/", sharedComp{}, nil, Shared(SharedPage{Entities: names, Query: query}))
	names[0], query[0] = "changed", "changed"
	scr, _ := a.Router.ScreenByPattern("/")
	if scr.Shared.Entities[0] != "posts" || !slices.Equal(scr.Shared.Query, []string{"a", "b"}) || scr.Shared.MaxAge != DefaultSharedMaxAge {
		t.Errorf("Shared = %+v", *scr.Shared)
	}
}

func TestSharedScreenHasNoPolicy(t *testing.T) {
	for _, path := range []string{"/x", "/x/:id"} {
		a := NewApp("x")
		a.Register(path, &sharedParamComp{}, nil, Shared(SharedPage{}))
		scr, _ := a.Router.ScreenByPattern(path)
		scr.WithPolicy(PolicyFunc(func(context.Context) Decision { return Decision{Kind: DecisionAllow} }))
		if got := panicText(a.Router.ValidateShared); !strings.Contains(got, path) {
			t.Errorf("%s: ValidateShared panics with %q", path, got)
		}
	}
}

func TestTagPageRecordsOnlyWhereTracked(t *testing.T) {
	TagPage(context.Background(), "posts:1")
	ctx, tags := TrackPageTags(context.Background())
	TagPage(ctx, "posts:1", "", "posts:1")
	TagPage(ctx, "tags")
	if got := tags(); !slices.Equal(got, []string{"posts:1", "tags"}) {
		t.Errorf("tags = %q", got)
	}
}
