package uiaudit

import "testing"

func TestNormalizeRoutePathPreservesQueryString(t *testing.T) {
	cases := map[string]string{
		"":                                   "/",
		"orders?status=open&sort=total":      "/orders?status=open&sort=total",
		"/orders?page=2":                     "/orders?page=2",
		"http://127.0.0.1:8080/items?q=shoe": "/items?q=shoe",
		"/?tab=billing":                      "/?tab=billing",
	}
	for in, want := range cases {
		if got := normalizeRoutePath(in); got != want {
			t.Errorf("normalizeRoutePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMatchEntityForRouteIsDeterministicAndIgnoresQuery(t *testing.T) {
	entities := map[string][]FieldSchema{
		"order":      {{Name: "id"}},
		"order_item": {{Name: "sku"}},
		"item":       {{Name: "title"}},
	}
	for i := 0; i < 32; i++ {
		name, _ := matchEntityForRoute("/order_items?status=open", entities)
		if name != "order_item" {
			t.Fatalf("iteration %d: got entity %q, want order_item", i, name)
		}
	}
}

func TestCheckRedirectGuardAllowsQueryStringsOnSamePath(t *testing.T) {
	s := &ProbeSession{}
	vp := ViewportSpec{Name: "desktop", Width: 1440, Height: 900}
	pctx := PageContext{Path: "/orders?status=open&page=2"}
	if _, err := s.checkRedirectGuard(pctx, vp, "light", "http://127.0.0.1:8080/orders?status=open&page=2", 200); err != nil {
		t.Fatalf("expected query-string navigation to same path to pass redirect guard, got %v", err)
	}
	if _, err := s.checkRedirectGuard(pctx, vp, "light", "http://127.0.0.1:8080/login", 200); err == nil {
		t.Fatal("expected redirect to /login to be flagged")
	}
	if !matchesAnyRoutePattern("/orders?status=open", []string{"/orders"}) {
		t.Fatal("expected custom rule route pattern /orders to match /orders?status=open")
	}
}
