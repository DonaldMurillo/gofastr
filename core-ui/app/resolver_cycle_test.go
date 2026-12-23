package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

func reads(k *app.Key[string]) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return k.Get(ctx) }
}

// renderInTime fails the test when the render of path is still waiting long after it should have answered.
func renderInTime(t *testing.T, ctx context.Context, a *app.App, path string) (*app.RenderResult, error) {
	t.Helper()
	type answer struct {
		res *app.RenderResult
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		res, err := a.RenderPageResult(ctx, path)
		ch <- answer{&res, err}
	}()
	select {
	case got := <-ch:
		return got.res, got.err
	case <-time.After(10 * time.Second):
		t.Fatalf("the render of %s waits for good", path)
		return nil, nil
	}
}

func TestResolverThatReadsItselfIsAnError(t *testing.T) {
	one, two, three := app.NewKey[string]("one"), app.NewKey[string]("two"), app.NewKey[string]("three")
	group := app.NewScreenGroup("/g", nil)
	group.Resolve(one.From(func(context.Context) (string, error) { return "the group's", nil }))
	inGroup := app.NewScreen("/g", &resolveScreen{keys: []*app.Key[string]{one}}).Resolve(one.From(reads(one)))
	group.Screen(inGroup, nil)
	alone := func(rs ...app.Resolver) *app.App {
		a := app.NewApp("t")
		scr := app.NewScreen("/g", &resolveScreen{keys: []*app.Key[string]{one}})
		for _, r := range rs {
			scr.Resolve(r)
		}
		a.RegisterScreen(scr, nil)
		return a
	}
	grouped := app.NewApp("t")
	grouped.Router.ScreenGroup(group)
	for _, tc := range []struct {
		name  string
		app   *app.App
		names string
	}{
		{"its own key", alone(one.From(reads(one))), "one -> one"},
		{"a screen's over its group's", grouped, "one -> one"},
		{"two that read each other", alone(one.From(reads(two)), two.From(reads(one))), "two -> one -> two"},
		{"a loop further down", alone(one.From(reads(two)), two.From(reads(three)), three.From(reads(two))), "three -> two -> three"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := renderInTime(t, context.Background(), tc.app, "/g")
			var pe *app.PageError
			if !errors.As(err, &pe) || !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("want the error page and an error with %q, got %v", tc.names, err)
			}
		})
	}
}

// Two fills load at once: each runs one of the resolvers, and each resolver reads the other's.
func TestResolversThatReadEachOtherFromTwoFillsAreAnError(t *testing.T) {
	a := app.NewApp("t")
	shell, outlets := labShell()
	a.SetDefaultLayout(shell)
	one, two := app.NewKey[string]("one"), app.NewKey[string]("two")
	oneRuns, twoRuns := make(chan struct{}), make(chan struct{})
	crossed := func(mine, other chan struct{}, k *app.Key[string]) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			close(mine)
			<-other
			return k.Get(ctx)
		}
	}
	scr := app.NewScreen("/x", &stubComp{html: "X"}).
		Fill(outlets.Toolbar, &resolveFill{key: one}).
		Fill(outlets.Aside, &resolveFill{key: two}).
		Resolve(one.From(crossed(oneRuns, twoRuns, two))).
		Resolve(two.From(crossed(twoRuns, oneRuns, one)))
	a.RegisterScreen(scr, nil)
	logs := captureSlog(t)
	res, err := renderInTime(t, context.Background(), a, "/x")
	if err != nil || !strings.Contains(string(res.HTML), "X") {
		t.Fatalf("the loop belongs to the two regions, not to the page: %v", err)
	}
	if s := logs.String(); !strings.Contains(s, "one -> two -> one") && !strings.Contains(s, "two -> one -> two") {
		t.Errorf("the log must name the resolvers in the loop: %s", s)
	}
}

// One reader has the resolver running; a second one waits for it, and its own context ends.
func TestWaitForAResolverEndsWithTheContext(t *testing.T) {
	a := app.NewApp("t")
	slow := app.NewKey[string]("slow")
	started, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	var second error
	scr := app.NewScreen("/s", &stubComp{html: "S"}).
		Resolve(slow.From(func(context.Context) (string, error) {
			close(started)
			<-release
			return "V", nil
		})).
		WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
			go func() {
				_, err := slow.Get(ctx)
				first <- err
			}()
			<-started
			ended, cancel := context.WithCancel(ctx)
			cancel()
			_, second = slow.Get(ended)
			close(release)
			return app.Decision{Kind: app.DecisionAllow}
		}))
	a.RegisterScreen(scr, nil)
	if _, err := renderInTime(t, context.Background(), a, "/s"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, context.Canceled) {
		t.Errorf("the reader whose context ended got %v, want context.Canceled", second)
	}
	if err := <-first; err != nil {
		t.Errorf("the reader that runs the resolver got %v, want its value", err)
	}
}
