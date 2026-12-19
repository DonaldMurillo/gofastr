package store

import (
	"context"
	"testing"
)

// One source fills a slice on a page: the first owner keeps it, the
// same owner may claim it again, another owner is refused, and each
// request starts with no claims. Outside the UI host every claim passes.
func TestClaimGivesASliceOneSourcePerPage(t *testing.T) {
	if !claim(context.Background(), "s", "a") || !claim(context.Background(), "s", "b") {
		t.Fatal("a claim outside the UI host was refused")
	}
	ctx := WithValues(context.Background())
	if !claim(ctx, "s", "a") {
		t.Fatal("the first claim was refused")
	}
	if !claim(ctx, "s", "a") {
		t.Fatal("the owner could not claim its slice again")
	}
	if claim(ctx, "s", "b") {
		t.Fatal("a second source claimed a slice another source fills")
	}
	if !claim(ctx, "t", "b") {
		t.Fatal("a claim on one slice blocked another slice")
	}
	if !claim(WithValues(context.Background()), "s", "b") {
		t.Fatal("a claim outlived its request")
	}
}
