package livehub

import (
	"fmt"
	"strings"
	"testing"
)

func TestPatternsParse(t *testing.T) {
	for _, bad := range []string{
		"", "a//b", "a/{x", "a/{x}/{x}", "a/{x-y}", "a/b c", "a/../b", "a/./b", "a/{}", "a/%41",
		strings.Repeat("a/", maxPatternSegs) + "a", strings.Repeat("a", MaxAddr+1),
	} {
		if _, err := parsePattern(bad); err == nil {
			t.Errorf("pattern %q parsed", bad)
		}
	}
	for _, good := range []string{"project/{project_id}", "doc/{id}/presence", "global", "a.b~c-d_e/{X1}"} {
		if _, err := parsePattern(good); err != nil {
			t.Errorf("pattern %q refused: %v", good, err)
		}
	}
}

// Two patterns some address would match are refused at registration, so
// an address always names one channel and one join.
func TestOverlappingPatternsPanic(t *testing.T) {
	for _, pair := range [][2]string{
		{"p/{a}", "p/{b}"},
		{"p/{a}", "p/x"},
		{"{a}/x", "p/{b}"},
	} {
		h := newTestHub(newMemStore())
		testChannel(h, pair[0], nil)
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s registered beside %s", pair[1], pair[0])
				}
			}()
			testChannel(h, pair[1], nil)
		}()
	}
	h := newTestHub(newMemStore())
	testChannel(h, "p/{a}", nil)
	testChannel(h, "p/{a}/x", nil)
	testChannel(h, "q/{a}", nil)
}

// An address percent-encodes each value as one segment, and match reads
// back only the one encoding address writes.
func TestAddressRoundTrips(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "doc/{id}/v/{rev}", nil)
	for _, p := range []map[string]string{
		{"id": "1", "rev": "2"},
		{"id": "a/b", "rev": "c d"},
		{"id": "ü?#", "rev": "%"},
	} {
		addr, err := address(c, p)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := c.match(addr)
		if !ok || got["id"] != p["id"] || got["rev"] != p["rev"] {
			t.Fatalf("%v → %q → %v, %v", p, addr, got, ok)
		}
		if ch, _, ok := h.channelFor(addr); !ok || ch != c {
			t.Fatalf("channelFor(%q) missed", addr)
		}
	}
	if _, err := address(c, map[string]string{"id": "1"}); err == nil || !strings.Contains(err.Error(), `"rev"`) {
		t.Fatalf("a missing param gave %v, want an error naming it", err)
	}
	if _, err := address(c, map[string]string{"id": strings.Repeat("x", MaxAddr), "rev": "1"}); err == nil {
		t.Fatal("an address past MaxAddr was made")
	}
	for _, bad := range []string{"doc/1/v", "doc/1/w/2", "doc/%2f/v/1", "doc/%zz/v/1", "doc/a%2Fb/v/1x/"} {
		if _, ok := c.match(bad); ok {
			t.Errorf("%q matched", bad)
		}
	}
}

// From and ForRecord name a param the pattern has, and a region follows
// only channels its App registered.
func TestRegistrationChecksNames(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "project/{project_id}", nil)
	mustPanic(t, "a From column mapped to a missing param", func() { h.AddSource(c, "issues", map[string]string{"project_id": "nope"}) })
	mustPanic(t, "a channel with no join", func() { h.RegisterChannel(&ChannelSpec{Pattern: "x/{a}"}) })
	other := newTestHub(newMemStore())
	foreign := &ChannelSpec{Pattern: "f/{a}"}
	mustPanic(t, "a region following an unregistered channel", func() {
		other.RegisterRegion(&RegionSpec{Name: "r", Channels: []*ChannelSpec{foreign}})
	})
	mustPanic(t, "Values with no read", func() { h.SetValues(c, nil) })
}

// A region whose params cannot fill a channel it follows panics naming
// both, instead of following nothing unnoticed; so does a ForRecord
// region missing its record param.
func TestRegionWithoutItsParamPanics(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "project/{project_id}", nil)
	spec := listRegion(h, c, "issues", "project_id")
	h.RenderRegion(asUser("u1"), spec, map[string]string{"project_id": "7"})
	msg := panicOf(func() { h.RenderRegion(asUser("u1"), spec, map[string]string{"projectId": "7"}) })
	if !strings.Contains(msg, spec.Name) || !strings.Contains(msg, "project_id") {
		t.Fatalf("panic %q does not name the region and the param", msg)
	}
	h.SetForRecord(spec, "projects", "id")
	msg = panicOf(func() { h.RenderRegion(asUser("u1"), spec, map[string]string{"project_id": "7"}) })
	if !strings.Contains(msg, spec.Name) || !strings.Contains(msg, `"id"`) {
		t.Fatalf("panic %q does not name the region and the record param", msg)
	}
}

func panicOf(fn func()) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = strings.TrimSpace(strings.ReplaceAll(fmt.Sprint(r), "\n", " "))
		}
	}()
	fn()
	return ""
}

func mustPanic(t *testing.T, what string, fn func()) {
	t.Helper()
	if panicOf(fn) == "" {
		t.Errorf("%s did not panic", what)
	}
}
