package store

import (
	"context"
	"testing"
)

// One source fills a slice on a page: the first owner keeps it, the
// same owner may claim it again, another owner is refused, and each
// request starts with no claims. Outside the UI host every claim passes.
func TestClaimGivesASliceOneSourcePerPage(t *testing.T) {
	if !Claim(context.Background(), "s", "a") || !Claim(context.Background(), "s", "b") {
		t.Fatal("a claim outside the UI host was refused")
	}
	ctx := WithValues(context.Background())
	if !Claim(ctx, "s", "a") {
		t.Fatal("the first claim was refused")
	}
	if !Claim(ctx, "s", "a") {
		t.Fatal("the owner could not claim its slice again")
	}
	if Claim(ctx, "s", "b") {
		t.Fatal("a second source claimed a slice another source fills")
	}
	if !Claim(ctx, "t", "b") {
		t.Fatal("a claim on one slice blocked another slice")
	}
	if !Claim(WithValues(context.Background()), "s", "b") {
		t.Fatal("a claim outlived its request")
	}
}
