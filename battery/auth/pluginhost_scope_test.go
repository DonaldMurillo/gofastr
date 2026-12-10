package auth_test

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework/pluginhost"
)

func TestPluginHostAllowRespectsAuthTokenScopes(t *testing.T) {
	ctx := auth.WithTokenScopes(context.Background(), []string{"document:write"})
	granted := []string{"document:write", "upload:images"}
	if !pluginhost.Allow(ctx, granted, "document:write") {
		t.Error("pluginhost.Allow denied document:write despite both plugin grant and auth token scope")
	}
	if pluginhost.Allow(ctx, granted, "upload:images") {
		t.Error("pluginhost.Allow allowed upload:images despite auth token lacking that scope")
	}
}
