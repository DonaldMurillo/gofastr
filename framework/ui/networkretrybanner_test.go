package ui

import (
	"strings"
	"testing"
)

func TestRetryBannerRequiresHealth(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic without HealthEndpoint")
		}
	}()
	NetworkRetryBanner(NetworkRetryBannerConfig{})
}

// HealthEndpoint went into the retry link's href with no URL policy,
// unlike every other anchor the kit renders.
func TestRetryBannerRefusesUnsafeHealth(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic on a javascript: HealthEndpoint")
		}
	}()
	NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "javascript:alert(1)"})
}

func TestRetryBannerHiddenByDefault(t *testing.T) {
	t.Parallel()
	got := string(NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/health"}))
	if !strings.Contains(got, "hidden=") {
		t.Errorf("expected hidden attribute by default, got: %s", got)
	}
}

func TestRetryBannerAttrs(t *testing.T) {
	t.Parallel()
	got := string(NetworkRetryBanner(NetworkRetryBannerConfig{
		HealthEndpoint: "/health",
		Title:          "Offline",
	}))
	for _, want := range []string{
		`data-cui-comp="ui-network-retry-banner"`,
		`role="alert"`,
		`href="/health"`,
		`data-hui-network-retry=""`,
		`data-hui-system-offline=""`,
		`data-hui-system=""`,
		"Offline",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q, got: %s", want, got)
		}
	}
	if strings.Contains(got, "aria-live=") {
		t.Errorf("network retry banner carries aria-live beside role=alert, announcing twice: %s", got)
	}
}

func TestRetryBannerDefaults(t *testing.T) {
	t.Parallel()
	got := string(NetworkRetryBanner(NetworkRetryBannerConfig{HealthEndpoint: "/h"}))
	for _, want := range []string{
		`data-hui-system-offline=""`, // default
		"Connection lost",            // default title
		"Retry now",                  // default retry label
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing default %q, got: %s", want, got)
		}
	}
}

func TestRetryBannerCustomRetryLabel(t *testing.T) {
	t.Parallel()
	got := string(NetworkRetryBanner(NetworkRetryBannerConfig{
		HealthEndpoint: "/h",
		RetryLabel:     "Try again",
	}))
	if !strings.Contains(got, "Try again") {
		t.Errorf("expected custom retry label, got: %s", got)
	}
}

func TestRetryBannerExtraAttrsOnRoot(t *testing.T) {
	t.Parallel()
	h := NetworkRetryBanner(NetworkRetryBannerConfig{
		HealthEndpoint: "/health",
		ExtraAttrs:     map[string]string{"data-test": "hook"},
	})
	wantRootHook(t, string(h), "banner root")
}
