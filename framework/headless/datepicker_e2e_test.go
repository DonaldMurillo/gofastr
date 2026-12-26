package headless

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const datepickerLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-datepicker'])`

func TestDateRangeUsesGridCalendar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tag, calendar string }{{"th-TH", "buddhist"}, {"fa-IR", "persian"}, {"th-TH-u-ca-gregory", "gregory"}, {"", "gregory"}} {
		t.Run(tc.tag, func(t *testing.T) {
			locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: tc.tag})
			ctx := datePickerServer(t, func(month string) DatePickerProps {
				return DatePickerProps{ID: "stay", Label: "Stay", Month: "2026-11-12",
					Strings: DefaultStrings().ForRequest(locale),
					Range:   &DateRange{StartName: "arrival", EndName: "departure", Start: "2026-05-03"},
					Island:  Island{Endpoint: "/island/cal", Signal: "stay-cal"}}
			})
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-12"]`)))
			if !pollTrue(ctx, fmt.Sprintf(`document.getElementById('stay-status').textContent.includes(
				%q ? new Date('2026-05-03T00:00:00Z').toLocaleDateString(
				  %q, {dateStyle:'full', timeZone:'UTC', calendar:%q}) : '2026-05-03')`, tc.tag, tc.tag, tc.calendar)) {
				var status string
				chromedptest.MustDo(t, ctx, chromedptest.Into(&status, chromedp.Text(chromedp.CSS(`#stay-status`))))
				t.Fatalf("range announcement uses another calendar or host locale: %q", status)
			}
		})
	}
}

func TestE2E_DatePickerLocaleCalendarsPostISO(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tag, calendar, month, year, first, firstDay, dayLabel, picked string }{
		{"th-TH", "buddhist", "มีนาคม", "2569", "2026-03-01", "1", "1 มีนาคม", "2026-03-21"},
		{"fa-IR", "persian", "فروردین", "۱۴۰۵", "2026-03-21", "۱", "۱۴۰۵ فروردین ۱, شنبه", "2026-04-02"},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: tc.tag})
			ctx := datePickerServer(t, func(month string) DatePickerProps {
				return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: month, Today: "2026-03-21",
					Strings: DefaultStrings().ForRequest(locale), Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
			})
			if !pollTrue(ctx, fmt.Sprintf(`(() => {
				const grid = document.querySelector('[data-hui-datepicker-grid]');
				const first = grid.querySelector('[data-hui-date]');
				const cap = document.querySelector('[data-hui-datepicker-caption]').textContent;
				return grid.dataset.huiDatepickerCalendarId === %q && first.dataset.huiDate === %q && first.textContent.trim() === %q &&
				  cap.includes(%q) && cap.includes(%q) && first.getAttribute('aria-label').includes(%q);
			})()`, tc.calendar, tc.first, tc.firstDay, tc.month, tc.year, tc.dayLabel)) {
				t.Fatalf("the grid did not render %s %s starting at %s", tc.month, tc.year, tc.first)
			}
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="`+tc.picked+`"]`)))
			if !pollTrue(ctx, `document.getElementById('due-status').textContent.trim().length > 0`) {
				t.Fatal("the date selection was not announced")
			}
			chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID("save")))
			if !pollTrue(ctx, fmt.Sprintf(`document.getElementById('got')?.textContent === %q`, "due="+tc.picked)) {
				t.Fatalf("the selected day did not submit as %s", tc.picked)
			}
		})
	}
}

func TestE2E_DatePickerNavigatesPersianMonths(t *testing.T) {
	t.Parallel()
	locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: "fa-IR"})
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: month, Today: "2026-03-21",
			Strings: DefaultStrings().ForRequest(locale), Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 160*time.Millisecond, "")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-03-21"]`)), dpKey(kb.PageDown), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '2026-05-22' &&
		document.querySelector('[data-hui-datepicker-caption]').textContent.includes('خرداد')`) {
		t.Fatal("two PageDown keys did not focus the first of Khordad")
	}
	chromedptest.MustDo(t, ctx, dpShiftKey(kb.PageUp))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '2025-05-22'`) {
		t.Fatal("Shift+PageUp did not move back one Persian year")
	}
}

func TestE2E_DatePickerPageKeysUseTheUnclippedMonth(t *testing.T) {
	t.Parallel()
	locale := i18n.WithContext(t.Context(), i18n.Locale{Tag: "fa-IR"})
	ctx := datePickerServer(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: orDefault(month, "0001-01-21"),
			Strings: DefaultStrings().ForRequest(locale), Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	})
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="0001-01-21"]`)), dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '0001-01-01'`) {
		t.Fatal("PageUp did not clamp focus to the first rendered day")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '0001-01-31'`) {
		t.Fatal("PageDown did not preserve day eleven of the Persian month")
	}
}

func TestE2E_DatePickerPreservesKeyOrderAfterTimeout(t *testing.T) {
	t.Parallel()
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due", Name: "due", Month: orDefault(month, "2026-11"),
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 400*time.Millisecond, "")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)),
		dpKey(kb.PageDown), dpKey(kb.PageDown), chromedptest.EvalInto(`(() => {
			const now = Date.now;
			Date.now = () => now() + 6000;
			try {
				document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {
					key: 'ArrowRight', bubbles: true, cancelable: true
				}));
			} finally {
				Date.now = now;
			}
		})()`, nil))
	if !pollTrue(ctx, `document.activeElement.dataset.huiDate === '2027-01-16'`) {
		t.Fatal("the calendar lost a key pressed after the month request timed out")
	}
}

// datePickerServer serves a page whose host form holds the picker,
// the island endpoint that answers DatePickerMonth for the asked
// month, and the form's target, which echoes what it received.
func datePickerServer(t *testing.T, props func(month string) DatePickerProps) context.Context {
	t.Helper()
	return datePickerServerWith(t, props, 0, "")
}

// datePickerServerWith is datePickerServer whose endpoint answers after
// delay, and with a 500 for the month failMonth.
func datePickerServerWith(t *testing.T, props func(month string) DatePickerProps, delay time.Duration, failMonth string) context.Context {
	t.Helper()
	page := `<form id="host" method="post" action="/submit">` +
		string(DatePicker(props(""), nil)) +
		`<button id="save" type="submit">Save</button></form>`
	b := startBehaviorServer(t, page, func(mux *http.ServeMux) {
		mux.HandleFunc("/island/cal", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(delay)
			if failMonth != "" && r.URL.Query().Get("month") == failMonth {
				http.Error(w, "no", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, DatePickerMonth(props(r.URL.Query().Get("month")), nil))
		})
		mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><p id="got">%s</p>`, html.EscapeString(r.PostForm.Encode()))
		})
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, datepickerLoaded) {
		t.Fatal("the picker's marker never loaded headless-datepicker")
	}
	return ctx
}

func dpKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.KeyEvent(key)
}

// dpShiftKey sends key with Shift held, the year jump's chord.
func dpShiftKey(key string) chromedp.Action[chromedp.Void] {
	return chromedp.KeyEvent(key, chromedp.KeyModifiers(chromedp.ModifierShift))
}

// The issue's bar: selecting a day round-trips. A click writes the day
// into the native input; the keys move through the grid and across a
// month, the island swapping the new month in with focus on the day
// the key named; Enter picks; and the host form posts the picked date
// to the server, exactly as a typed one would.
func TestE2E_DatePickerSelectingADayRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := datePickerServer(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month: orDefault(month, "2026-11"), Today: "2026-11-02",
			Days:   map[string]DateDay{"2026-11-20": {Disabled: true, Note: "Closed"}},
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	})

	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-12"]`)))
	if !pollTrue(ctx, `document.getElementById('due').value === '2026-11-12' &&
		document.querySelector('[data-hui-date="2026-11-12"]').closest('td').getAttribute('aria-selected') === 'true' &&
		document.querySelector('[data-hui-date="2026-11-02"]').closest('td').getAttribute('aria-selected') === 'false'`) {
		t.Fatal("a click did not write the day into the native input and mark its cell")
	}
	if !pollTrue(ctx, `document.getElementById('due-status').textContent === 'Thursday, November 12, 2026 selected.'`) {
		t.Fatal("the pick was not announced")
	}

	// A refused day stays reachable but picks nothing.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-20"]`)))
	if !pollTrue(ctx, `document.getElementById('due').value === '2026-11-12'`) {
		t.Fatal("a disabled day was picked")
	}

	// Arrows move focus a day and a week, and the tab stop follows.
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-12"]`)), dpKey(kb.ArrowRight), dpKey(kb.ArrowDown))
	if !pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '2026-11-20' &&
		document.activeElement.getAttribute('tabindex') === '0' &&
		document.querySelectorAll('#due-calendar [tabindex="0"]').length === 1`) {
		t.Fatal("ArrowRight then ArrowDown did not move focus to November 20 with one tab stop")
	}

	// PageDown crosses the month: the island swaps December in and
	// focus lands on the same day of it.
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'December 2026' &&
		document.activeElement.getAttribute('data-hui-date') === '2026-12-20'`) {
		t.Fatal("PageDown did not swap December in with focus on December 20")
	}
	if !pollTrue(ctx, `document.getElementById('due-status').textContent === 'December 2026'`) {
		t.Fatal("the new month was not announced")
	}
	// The swapped month knows nothing of the pick; the module marks it
	// from the input, so going back to November shows the 12th again,
	// on the cell and on the focusable button.
	chromedptest.MustDo(t, ctx, dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'November 2026' &&
		document.activeElement.getAttribute('data-hui-date') === '2026-11-20' &&
		document.querySelector('[data-hui-date="2026-11-12"]').closest('td').getAttribute('aria-selected') === 'true' &&
		document.querySelector('[data-hui-date="2026-11-12"]').getAttribute('aria-pressed') === 'true'`) {
		t.Fatal("back in November, the 12th is not marked as the pick")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '2026-12-20'`) {
		t.Fatal("PageDown did not return to December 20")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.ArrowLeft), chromedptest.PressEnter())
	if !pollTrue(ctx, `document.getElementById('due').value === '2026-12-19' &&
		document.querySelector('[data-hui-date="2026-12-19"]').closest('td').getAttribute('aria-selected') === 'true'`) {
		t.Fatal("Enter on December 19 did not pick it")
	}

	// Shift+PageUp is a year back, through the year anchor.
	chromedptest.MustDo(t, ctx, dpShiftKey(kb.PageUp))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'December 2025' &&
		document.activeElement.getAttribute('data-hui-date') === '2025-12-19'`) {
		t.Fatal("Shift+PageUp did not move a year back")
	}

	// A mouse on the nav anchor keeps focus on it across the swap.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-datepicker-nav="next-year"]`)))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'December 2026' &&
		document.activeElement.getAttribute('data-hui-datepicker-nav') === 'next-year' &&
		document.querySelector('[data-hui-date="2026-12-19"]').closest('td').getAttribute('aria-selected') === 'true'`) {
		t.Fatal("the next-year anchor did not keep focus, or the swapped month lost the pick's mark")
	}

	// Typing a date in the native input moves the mark with it.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('due'); i.value = '2026-12-03'; i.dispatchEvent(new Event('input', {bubbles: true})); })()`))
	if !pollTrue(ctx, `document.querySelector('[data-hui-date="2026-12-03"]').closest('td').getAttribute('aria-selected') === 'true' &&
		document.querySelector('[data-hui-date="2026-12-19"]').closest('td').getAttribute('aria-selected') === 'false'`) {
		t.Fatal("a typed date did not move the grid's mark")
	}

	// The round trip: the host form posts the native input's value.
	// The announcement lands in the unstyled status region and moves
	// what is under it, so the click on Save waits for it.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-12-24"]`)))
	if !pollTrue(ctx, `document.getElementById('due-status').textContent === 'Thursday, December 24, 2026 selected.'`) {
		t.Fatal("the last pick was not announced")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`save`)))
	if !pollTrue(ctx, `!!document.getElementById('got') && document.getElementById('got').textContent === 'due_on=2026-12-24'`) {
		var got string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.body ? document.body.innerText : ''`, &got))
		t.Fatalf("the form did not post the picked date; the page says %q", got)
	}
}

// A range: the first pick is the start and asks for the end, the
// second is the end and the cells between are marked; a pick before
// the start restarts the range; both inputs post.
func TestE2E_DatePickerPicksARange(t *testing.T) {
	t.Parallel()
	ctx := datePickerServer(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "stay", Label: "Stay",
			Range:  &DateRange{StartName: "check_in", EndName: "check_out"},
			Month:  orDefault(month, "2026-11"),
			Island: Island{Endpoint: "/island/cal", Signal: "stay-cal"}}
	})
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-10"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-start').value === '2026-11-10' && document.getElementById('stay-end').value === '' &&
		document.getElementById('stay-status').textContent === 'Tuesday, November 10, 2026 selected. Choose the end date.'`) {
		t.Fatal("the first pick did not set the start and ask for the end")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-13"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-end').value === '2026-11-13' &&
		document.querySelector('[data-hui-date="2026-11-11"]').closest('td').getAttribute('data-hui-datepicker-range') === 'inside' &&
		document.querySelector('[data-hui-date="2026-11-13"]').closest('td').getAttribute('data-hui-datepicker-range') === 'end' &&
		document.querySelectorAll('#stay-calendar td[aria-selected="true"]').length === 4 &&
		document.getElementById('stay-status').textContent === 'Tuesday, November 10, 2026 to Friday, November 13, 2026 selected.'`) {
		t.Fatal("the second pick did not set the end and mark the range")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-11-05"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-start').value === '2026-11-05' && document.getElementById('stay-end').value === '' &&
		document.querySelectorAll('#stay-calendar td[aria-selected="true"]').length === 1`) {
		t.Fatal("a pick after a whole range did not restart it")
	}
	// The end in the next month: the range crosses the swap.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-datepicker-nav="next-month"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-caption').textContent === 'December 2026'`) {
		t.Fatal("the next-month anchor did not swap December in")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`[data-hui-date="2026-12-02"]`)))
	if !pollTrue(ctx, `document.getElementById('stay-end').value === '2026-12-02' &&
		document.querySelector('[data-hui-date="2026-12-01"]').closest('td').getAttribute('data-hui-datepicker-range') === 'inside' &&
		document.getElementById('stay-status').textContent === 'Thursday, November 5, 2026 to Wednesday, December 2, 2026 selected.'`) {
		t.Fatal("an end in the next month did not mark the days before it")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`save`)))
	if !pollTrue(ctx, `!!document.getElementById('got') && document.getElementById('got').textContent === 'check_in=2026-11-05&check_out=2026-12-02'`) {
		t.Fatal("the form did not post the range")
	}
}

// On a right-to-left page ArrowLeft is the next day and ArrowRight the
// one before, the way the grid is read; Home and End are the week's
// first and last drawn days, whatever the direction.
func TestE2E_DatePickerKeysFollowTheDirection(t *testing.T) {
	t.Parallel()
	box := DatePicker(DatePickerProps{ID: "rtl", Label: "Date", Name: "d", Month: "2026-11",
		Island: Island{Endpoint: "/island/none", Signal: "rtl-cal"}}, nil)
	b := startBehaviorServer(t, `<div dir="rtl">`+string(box)+`</div>`)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, datepickerLoaded) {
		t.Fatal("the picker's marker never loaded headless-datepicker")
	}
	at := func(want string) bool {
		return pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '`+want+`'`)
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-11"]`)), dpKey(kb.ArrowLeft))
	if !at("2026-11-12") {
		t.Fatal("ArrowLeft on a right-to-left page did not move to the next day")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.ArrowRight), dpKey(kb.ArrowRight))
	if !at("2026-11-10") {
		t.Fatal("ArrowRight on a right-to-left page did not move to the day before")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.Home))
	if !at("2026-11-08") {
		t.Fatal("Home did not move to the week's first day")
	}
	chromedptest.MustDo(t, ctx, dpKey(kb.End))
	if !at("2026-11-14") {
		t.Fatal("End did not move to the week's last day")
	}
}

// The month loads slowly, and the reader does not wait for it. Keys
// pressed during the load count from the day the last one asked for,
// so three quick PageDowns land three months on; an arrow across the
// month's edge crosses it; and a reader who has moved to another field
// by the time the month lands keeps their place.
func TestE2E_DatePickerKeepsUpWithTheReader(t *testing.T) {
	t.Parallel()
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month: orDefault(month, "2026-11"), Max: "2027-03-31",
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 400*time.Millisecond, "")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)),
		dpKey(kb.PageDown), dpKey(kb.PageDown), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'February 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-02-15'`) {
		t.Fatal("three quick PageDowns did not land on February 15")
	}
	// A key toward a month past Max does nothing, and focus stays put.
	chromedptest.MustDo(t, ctx, dpKey(kb.PageDown), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'March 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-03-15'`) {
		t.Fatal("PageDown did not reach March 15")
	}
	time.Sleep(600 * time.Millisecond)
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'March 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-03-15' &&
		document.querySelector('[data-hui-datepicker-nav="next-month"]').getAttribute('aria-disabled') === 'true'`) {
		t.Fatal("a key toward a month past Max moved the calendar or lost focus")
	}
	// ArrowRight from the month's last day crosses into the next.
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2027-03-31"]`)), dpKey(kb.ArrowUp), dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.activeElement.getAttribute('data-hui-date') === '2027-02-24'`) {
		t.Fatal("ArrowUp then PageUp did not land on February 24")
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2027-02-28"]`)), dpKey(kb.ArrowRight))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'March 2027' &&
		document.activeElement.getAttribute('data-hui-date') === '2027-03-01'`) {
		t.Fatal("ArrowRight from February 28 did not cross into March 1")
	}
	// The reader leaves for the input while a month loads.
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2027-03-01"]`)), dpKey(kb.PageUp),
		chromedp.Focus(chromedp.ID(`due`)))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'February 2027'`) {
		t.Fatal("PageUp did not load February")
	}
	time.Sleep(200 * time.Millisecond)
	if !pollTrue(ctx, `document.activeElement === document.getElementById('due')`) {
		t.Fatal("the month landing took focus back from the field the reader moved to")
	}
}

// A month that fails to load says so (the kernel's toast titled by the
// anchor), the calendar stays on the month it had, and the keys still
// work afterwards.
func TestE2E_DatePickerSaysAFailedMonth(t *testing.T) {
	t.Parallel()
	ctx := datePickerServerWith(t, func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month:  orDefault(month, "2026-11"),
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}, 0, "2026-12")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)), dpKey(kb.PageDown))
	if !pollTrue(ctx, `document.body.innerText.includes('The month could not be loaded.')`) {
		t.Fatal("a failed month was not said")
	}
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'November 2026'`) {
		t.Fatal("a failed month changed the calendar")
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-date="2026-11-15"]`)), dpKey(kb.PageUp))
	if !pollTrue(ctx, `document.getElementById('due-caption').textContent === 'October 2026'`) {
		t.Fatal("the keys stopped working after a failed month")
	}
}

// Without script the month anchors are plain links to the page itself:
// the page reads the month from its query and renders that month, and
// the native input still submits.
func TestE2E_DatePickerChangesMonthWithoutScript(t *testing.T) {
	t.Parallel()
	props := func(month string) DatePickerProps {
		return DatePickerProps{ID: "due", Label: "Due date", Name: "due_on",
			Month: orDefault(month, "2026-11"), Path: "/book",
			Island: Island{Endpoint: "/island/cal", Signal: "due-cal"}}
	}
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/book", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html><head><title>book</title></head><body><span id="ready">ready</span>%s</body></html>`,
				DatePicker(props(r.URL.Query().Get("month")), nil))
		})
	})
	ctx := freshBehaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedptest.Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
		chromedp.Navigate(b.srv.URL+"/book"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Click(chromedp.CSS(`[data-hui-datepicker-nav="next-month"]`)))
	if !pollTrue(ctx, `location.pathname + location.search === '/book?month=2026-12' &&
		document.getElementById('due-caption').textContent === 'December 2026'`) {
		t.Fatal("without script, the next-month anchor did not load December")
	}
}
