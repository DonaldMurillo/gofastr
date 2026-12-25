package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

var axeComponentsAllowlist = map[string]string{
	"landmark-unique":                     "demos render multiple instances of one landmark component on purpose",
	"landmark-complementary-is-top-level": "framework Callout/AnchoredRail/StepRail landmarks used inline in component demos, not as top-level regions",
	"heading-order":                       "gallery shows components in isolation, so their internal headings sit directly under the page h1",
}

var axePageAllowlist = map[string]string{}

func axeAllowlistFor(path string) map[string]string {
	if strings.HasPrefix(path, "/components/") {
		return axeComponentsAllowlist
	}
	if path == "/headless/rail" {
		return map[string]string{"landmark-complementary-is-top-level": "headless.Rail demo renders an inline <aside> preview inside <main>"}
	}
	switch path {
	case "/headless/carousel", "/headless/multiselect", "/headless/numberinput", "/headless/pagination", "/headless/sidebar", "/headless/taginput":
		return map[string]string{"target-size": "unstyled raw browser-default headless preview intentionally ships zero CSS; styled /components/* wrappers enforce 44px touch targets"}
	}
	return nil
}

func axeScanOptsFor(path string) []axetest.ScanOption {
	if strings.HasPrefix(path, "/components/") {
		return []axetest.ScanOption{axetest.WithDisabledRules("region"), axetest.WithEnabledRules("target-size")}
	}
	return []axetest.ScanOption{axetest.WithEnabledRules("target-size")}
}

func runAxeIn(t *testing.T, browser context.Context, base, path, viewport string, w, h int64) []axetest.Violation {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var actions []chromedp.Action[chromedp.Void]
	if w > 0 {
		actions = append(actions, chromedp.EmulateViewport(w, h))
	}
	actions = append(actions, chromedp.Navigate(base+path), axetest.WaitReady())
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Errorf("axe setup on %s (%s): %v", path, viewport, err)
		return nil
	}
	vs, err := axetest.ScanSchemes(ctx, axetest.Schemes, axeAllowlistFor(path), axeScanOptsFor(path)...)
	if err != nil {
		t.Errorf("axe on %s (%s): %v", path, viewport, err)
	}
	return vs
}

func axePages(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range componentCatalog {
		if _, ok := axePageAllowlist[c.Slug]; !ok {
			out = append(out, "/components/"+c.Slug)
		}
	}
	for _, d := range flatDocs() {
		out = append(out, docPagePath(d.Slug))
	}
	for _, g := range headlessGroups {
		for _, spec := range g.Specs {
			out = append(out, headlessPath(spec.Name))
		}
	}
	out = append(out, "/", "/docs/", "/examples", "/examples/workspace", "/examples/canvas", "/examples/workflow", "/kiln", "/seo", "/seo-bundle", "/components/", "/headless/", wizardDemoPath)
	for _, r := range landingRoutes {
		out = append(out, landingRoutePath(r.Segment), dashboardRoutePath(r.Segment))
	}
	sort.Strings(out)
	return out
}

type pageResult struct {
	path, viewport string
	violations     []axetest.Violation
}

func shardItems(items []pageResult, shard, shards int) ([]pageResult, error) {
	var out []pageResult
	for i, it := range items {
		if i%shards == shard {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("shard %d/%d selected none of %d items", shard, shards, len(items))
	}
	return out, nil
}

func parseAxeShard(v string) (shard, shards int, err error) {
	if v == "" {
		return 0, 1, nil
	}
	k, n, ok := strings.Cut(v, "/")
	if !ok {
		return 0, 0, fmt.Errorf("want k/n, got %q", v)
	}
	shard, err = strconv.Atoi(k)
	if err != nil {
		return 0, 0, fmt.Errorf("want k/n with integer k, got %q", v)
	}
	shards, err = strconv.Atoi(n)
	if err != nil {
		return 0, 0, fmt.Errorf("want k/n with integer n, got %q", v)
	}
	if shards < 1 || shard < 0 || shard >= shards {
		return 0, 0, fmt.Errorf("want 0 <= k < n, got %q", v)
	}
	return shard, shards, nil
}

func buildAxeItems(pages []string) []pageResult {
	var items []pageResult
	for _, p := range pages {
		items = append(items, pageResult{path: p, viewport: "desktop"})
	}
	mobileSubset := []string{
		"/", "/philosophy", "/get-started", "/components/", "/headless/", "/headless/button", "/headless/table",
		"/components/datatable", "/components/filtertoolbar", "/components/multiselect", "/components/recordsummary",
		"/components/metricband", "/components/toggleaction", "/components/pagination", "/examples/canvas", "/examples/workflow",
	}
	for _, r := range landingRoutes {
		mobileSubset = append(mobileSubset, landingRoutePath(r.Segment), dashboardRoutePath(r.Segment))
	}
	for _, p := range mobileSubset {
		items = append(items, pageResult{path: p, viewport: "mobile"})
	}
	return items
}

func reportAxeViolations(t *testing.T, it pageResult) {
	t.Helper()
	t.Errorf("axe violations on %s [%s]:", it.path, it.viewport)
	for _, v := range it.violations {
		t.Errorf("  • [%s · %s · %s scheme] %s", v.ID, v.Impact, v.Scheme, v.Help)
		for _, n := range v.Nodes {
			t.Errorf("    target=%v  html=%s", n.Target, firstN(n.HTML, 160))
		}
	}
}

func TestAxe_AllPagesAreClean(t *testing.T) {
	skipShort(t)
	base := siteE2EServer(t)
	pages := axePages(t)
	if len(pages) == 0 {
		t.Fatal("no pages discovered")
	}
	browser := axetest.NewBrowser(t)
	mustDo(t, browser, chromedp.Navigate("about:blank"))
	items := buildAxeItems(pages)
	shard, shards, err := parseAxeShard(os.Getenv("GOFASTR_AXE_SHARD"))
	if err != nil {
		t.Fatalf("GOFASTR_AXE_SHARD: %v", err)
	}
	selected, err := shardItems(items, shard, shards)
	if err != nil {
		t.Fatalf("axe: %v", err)
	}
	any := false
	for i := range selected {
		it := &selected[i]
		var w, h int64
		if it.viewport != "desktop" {
			w, h = 390, 844
		}
		it.violations = runAxeIn(t, browser, base, it.path, it.viewport, w, h)
		if len(it.violations) > 0 {
			any = true
			reportAxeViolations(t, *it)
		}
	}
	t.Logf("axe: shard %d/%d scanned %d of %d items", shard, shards, len(selected), len(items))
	if any {
		t.Errorf("\nfix violations or add a justified rule id to axeComponentsAllowlist in axe_test.go")
	}
}

func TestParseAxeShard(t *testing.T) {
	for in, want := range map[string][2]int{"": {0, 1}, "0/1": {0, 1}, "0/2": {0, 2}, "1/2": {1, 2}, "3/4": {3, 4}} {
		if k, n, err := parseAxeShard(in); err != nil || k != want[0] || n != want[1] {
			t.Errorf("%q: got %d/%d err=%v, want %d/%d", in, k, n, err, want[0], want[1])
		}
	}
	for _, in := range []string{"2/2", "-1/2", "0/0", "1", "a/2", "1/b", "1/2/3", "/", " 0/2"} {
		if _, _, err := parseAxeShard(in); err == nil {
			t.Errorf("%q: accepted, want error", in)
		}
	}
}

func verifyShardPartition(t *testing.T, items []pageResult, shards int) {
	t.Helper()
	seen := map[string]int{}
	for shard := range shards {
		if got, err := shardItems(items, shard, shards); err == nil {
			for _, it := range got {
				seen[it.path]++
			}
		}
	}
	for _, it := range items {
		if seen[it.path] != 1 {
			t.Fatalf("total=%d shards=%d: %s selected %d times", len(items), shards, it.path, seen[it.path])
		}
	}
}

func TestAxeShardsPartitionTheWork(t *testing.T) {
	for _, total := range []int{1, 2, 7, 100} {
		items := make([]pageResult, total)
		for i := range items {
			items[i] = pageResult{path: fmt.Sprintf("/%d", i)}
		}
		for shards := 1; shards <= 4; shards++ {
			verifyShardPartition(t, items, shards)
		}
	}
}

func TestShardItemsRefusesEmptySelection(t *testing.T) {
	one := []pageResult{{path: "/"}}
	if got, err := shardItems(one, 1, 2); err == nil {
		t.Fatalf("shard 1/2 selected %d items without error", len(got))
	}
	if got, err := shardItems(one, 0, 2); err != nil || len(got) != 1 {
		t.Fatalf("shard 0/2: got %d items, err %v", len(got), err)
	}
}
