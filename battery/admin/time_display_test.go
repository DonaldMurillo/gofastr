package admin

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func getWith(h http.Handler, path, cookies string) string {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Cookie", cookies)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	return rr.Body.String()
}

var chosenOption = regexp.MustCompile(`<option[^>]*\bselected\b[^>]*>([^<]*)<`)

func chosen(body string) string {
	var out []string
	for _, m := range chosenOption.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, ", ")
}

// The Appearance card shows the reader's zone and clock, or the app's defaults.
func TestAccountPageShowsTheTimeChoices(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	plain := setup(t, nil, Config{}, nil).as(theAdmin)
	zoned := setup(t, nil, Config{Time: browserzone.Display{Zone: tokyo, Hours: i18n.Hour24}}, nil).as(theAdmin)
	for _, c := range []struct {
		name, cookies, want string
		h                   http.Handler
	}{
		{"browser", "gofastr_tz=Europe%2FBerlin", "This browser (Europe/Berlin), Automatic", plain},
		{"chosen", "gofastr_zone=UTC; gofastr_hours=12", "UTC, 12-hour", plain},
		{"app default", "", "Asia/Tokyo, 24-hour", zoned},
		{"chosen over the app", "gofastr_zone=browser; gofastr_hours=auto", "This browser (UTC), Automatic", zoned},
	} {
		body := getWith(c.h, "/admin/account", c.cookies)
		if got := chosen(body); got != c.want {
			t.Errorf("%s: selected %q, want %q", c.name, got, c.want)
		}
		for _, kind := range []string{"zone", "hours"} {
			if !strings.Contains(body, `data-cui-time-choice="`+kind+`"`) {
				t.Errorf("%s: no %s choice", c.name, kind)
			}
		}
	}
}

// The audit log writes its times in the reader's zone, 20:00 UTC being the next day in Tokyo, while its
// day filter stays in UTC days.
func TestAuditFollowsTheReadersZone(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.seedAudit("a1", "", "posts", "create", "r-1", "u1", time.Date(2026, 3, 4, 20, 0, 0, 0, time.UTC))
	const tokyo = "gofastr_zone=Asia%2FTokyo; gofastr_hours=24"
	for _, c := range []struct {
		cookies, day string
		rows         int
	}{{tokyo, "2026-03-04", 1}, {tokyo, "2026-03-05", 0}, {"gofastr_zone=UTC", "2026-03-04", 1}, {"gofastr_zone=UTC", "2026-03-05", 0}} {
		body := getWith(x.as(theAdmin), "/admin/audit?from="+c.day+"&to="+c.day, c.cookies)
		if got := auditRowsShown(body); got != c.rows {
			t.Errorf("%s on %s: %d rows, want %d", c.cookies, c.day, got, c.rows)
		}
		if !strings.Contains(body, `value="`+c.day+`"`) {
			t.Errorf("%s: the filter does not keep %s", c.cookies, c.day)
		}
	}
	if body := getWith(x.as(theAdmin), "/admin/audit", tokyo); !strings.Contains(body, `title="Mar 5, 2026, 05:00:00 `) || !strings.Contains(body, `datetime="2026-03-04T20:00:00Z"`) {
		t.Error("the row's time is not Tokyo's on a 24-hour clock, or its datetime moved")
	}
}

// An app's page, its part, its action and its card all get the reader's zone in their request.
func TestAppSlotsGetTheReadersZone(t *testing.T) {
	zone := func(r *http.Request) string {
		z, _ := browserzone.Zone(r.Context())
		return "zone=" + z.String()
	}
	draw := func(r *http.Request) (component.Component, error) { return says(zone(r))(r) }
	p := page("/slots", "Slots", draw)
	p.Part = draw
	p.Action = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(zone(r))) }
	h := setup(t, nil, Config{Pages: []Page{p}, Cards: []Card{{Key: "slot", Title: i18n.Define("test.slot", "Slot"), Build: draw, Poll: time.Minute}}}, nil).as(theAdmin)
	for name, r := range map[string]*http.Request{
		"page":   httptest.NewRequest(http.MethodGet, "/admin/slots", nil),
		"part":   httptest.NewRequest(http.MethodGet, PagePartPath("/admin", "/slots"), nil),
		"card":   httptest.NewRequest(http.MethodGet, "/admin/_card/slot", nil),
		"action": newPost(PageActionPath("/admin", "/slots"), nil),
	} {
		r.Header.Set("Cookie", "gofastr_zone=Asia%2FTokyo")
		if rr := serve(h, r); !strings.Contains(rr.Body.String(), "zone=Asia/Tokyo") {
			t.Errorf("%s (%d) does not see the reader's zone", name, rr.Code)
		}
	}
}
