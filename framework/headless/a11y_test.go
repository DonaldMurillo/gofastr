package headless

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	stdhtml "html"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestEveryTextControlCarriesItsDescription(t *testing.T) {
	cases := map[string]render.HTML{
		"Input":    Input(InputProps{Name: "a", ID: "a", DescribedBy: "a-hint"}, nil),
		"Textarea": Textarea(TextareaProps{Name: "b", ID: "b", DescribedBy: "b-hint"}, nil),
		"Select":   Select(SelectProps{Name: "c", ID: "c", DescribedBy: "c-hint", Options: []Option{{Value: "1", Label: "One"}}}, nil),
		"Password": Password(PasswordProps{Name: "d", ID: "d", DescribedBy: "d-hint"}, nil),
		"Color":    Color(ColorProps{Name: "e", ID: "e", DescribedBy: "e-hint"}, nil),
	}
	for name, got := range cases {
		has(t, got, `aria-describedby=`, name+" drops the description it was handed")
	}
}

func TestFieldWiresLabelHintAndErrorToTheControl(t *testing.T) {
	got := Field(FieldProps{Label: "Port", For: "port", Hint: "1–65535"}, nil, func(c FieldControl) render.HTML {
		return Input(InputProps{Name: "port", ID: c.ID, DescribedBy: c.DescribedBy}, nil)
	})
	hasAll(t, got, `for="port"`, `id="port-hint"`, `aria-describedby="port-hint"`)

	bad := Field(FieldProps{Label: "Port", For: "p2", Hint: "1–65535", Error: "Already in use."}, nil, func(c FieldControl) render.HTML {
		return Input(InputProps{Name: "p2", ID: c.ID, DescribedBy: c.DescribedBy, Invalid: c.Invalid}, nil)
	})
	hasAll(t, bad, `aria-describedby="p2-error p2-hint"`, `aria-invalid="true"`)
	hasNone(t, bad, `role="alert"`)
}

func TestRequiredIsAStateNotADecoration(t *testing.T) {
	got := Field(FieldProps{Label: "Name", For: "n", Required: true}, nil, func(c FieldControl) render.HTML {
		return Input(InputProps{Name: "n", ID: c.ID, Required: c.Required}, nil)
	})
	hasAll(t, got, `required=""`)
}

func TestChoiceLabelWrapsItsControl(t *testing.T) {
	got := Choice(ChoiceProps{Type: "checkbox", Name: "tls", Label: "Force HTTPS"}, nil)
	if !strings.HasPrefix(string(got), "<label") {
		t.Errorf("a choice is not wrapped by its label: %s", got)
	}
	hasAll(t, got, `type="checkbox"`)
}

func TestSwitchIsACheckboxThatSaysItIsASwitch(t *testing.T) {
	hasAll(t, Switch(SwitchProps{Name: "auto", Label: "Auto-deploy"}, nil), `type="checkbox"`, `role="switch"`)
}

func TestChoiceGroupCarriesItsQuestion(t *testing.T) {
	got := Group(GroupProps{Legend: "Restart policy"}, nil, Choice(ChoiceProps{Type: "radio", Name: "r", Value: "always", Label: "Always"}, nil))
	hasAll(t, got, "<fieldset", "<legend")
}

func TestPaginationIsNavigationWithACurrentPage(t *testing.T) {
	got := Pagination(PaginationProps{Page: 2, Pages: 5, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: fixtureIsland}, nil)
	hasAll(t, got, "<nav", `aria-current="page"`)
	if n := count(got, `aria-current="page"`); n != 1 {
		t.Errorf("exactly one page is current, found %d", n)
	}
}

func TestTableIsATableWithScopedColumnHeaders(t *testing.T) {
	got := Table(TableProps{
		Caption: "Applications",
		Columns: []Column{{Key: "name", Header: "Name", Sortable: true}, {Key: "env", Header: "Environment"}},
		Rows:    []Row{{Cells: map[string]render.HTML{"name": render.Text("blog"), "env": render.Text("production")}}},
	}, nil)
	hasAll(t, got,
		`<table role="table"><caption data-cui-internal="" id="table-applications-caption">Applications</caption>`+
			`<thead data-cui-internal="" role="rowgroup"><tr role="row"><th role="columnheader" scope="col"><a href="?dir=asc&amp;sort=name">Name</a></th>`+
			`<th role="columnheader" scope="col">Environment</th></tr></thead>`,
		`<tbody role="rowgroup"><tr role="row"><td data-label="Name" role="cell">blog</td><td data-label="Environment" role="cell">production</td></tr></tbody></table>`,
	)
}

func TestTableScrollRegionIsFocusableAndNamedByItsCaption(t *testing.T) {
	got := Table(TableProps{ID: "apps", Caption: "Applications", Columns: []Column{{Key: "name", Header: "Name"}}, Rows: []Row{{Cells: map[string]render.HTML{"name": render.Text("blog")}}}}, nil)
	hasAll(t, got, `<div aria-labelledby="apps-caption" data-hui-table-scroll="" role="region" tabindex="0"><table role="table"><caption data-cui-internal="" id="apps-caption">Applications</caption>`)

	unnamed := Table(TableProps{Columns: []Column{{Key: "name", Header: "Name"}}}, nil)
	hasNone(t, unnamed, "aria-labelledby")
	hasAll(t, unnamed, `<div data-cui-internal="" data-hui-table-scroll="" role="region" tabindex="0"><table role="table">`)
}

func TestStepsSayWhichStepIsCurrent(t *testing.T) {
	hasAll(t, Steps(StepsProps{Steps: []Step{{Label: "Account"}, {Label: "Plan"}, {Label: "Pay"}}, Current: 2}, nil), `aria-current=`)
}

func TestAlertDoesNotAnnounceByDefault(t *testing.T) {
	hasNone(t, Alert(AlertProps{Title: "3 apps need attention"}, nil), `role="alert"`, `role="status"`)
	hasAll(t, Alert(AlertProps{Title: "Deploy failed", Live: LiveAssertive}, nil), `role="alert"`)
	hasAll(t, Alert(AlertProps{Title: "Backup finished", Live: LivePolite}, nil), `role="status"`)
}

func TestAlertDoesNotStateItsRoleTwice(t *testing.T) {
	hasNone(t, Alert(AlertProps{Title: "Deploy failed", Live: LiveAssertive}, nil), "aria-live=")
}

func TestAlertToneSurvivesWithoutColour(t *testing.T) {
	got := Alert(AlertProps{Title: "Certificate expired", ToneWord: "Error"}, nil)
	hasAll(t, got, "Error: ")
	if strings.Index(string(got), "Error: ") > strings.Index(string(got), "Certificate expired") {
		t.Error("the tone word is read after the title it qualifies")
	}
}

func TestAlertDismissNamesWhatItDismisses(t *testing.T) {
	hasAll(t, Alert(AlertProps{Title: "Deploy failed", DismissHref: "/x", Island: fixtureIsland}, nil), `aria-label="Dismiss: Deploy failed"`)
}

func TestSectionIsALandmarkOnlyWhenItIsNamed(t *testing.T) {
	hasAll(t, Section(SectionProps{Title: "Running apps"}, nil, render.HTML("<p>x</p>")), "<section", "aria-labelledby=", "<h2")
	hasNone(t, Section(SectionProps{}, nil, render.HTML("<p>x</p>")), "<section", "aria-labelledby=")
}

func TestSectionNameResolvesToItsHeading(t *testing.T) {
	got := string(Section(SectionProps{Title: "Running apps"}, nil))
	_, rest, ok := strings.Cut(got, `aria-labelledby="`)
	if !ok {
		t.Fatal("no accessible name")
	}
	id, _, _ := strings.Cut(rest, `"`)
	hasAll(t, got, `id="`+id+`"`)
}

func TestSectionHeadingLevelIsHonoured(t *testing.T) {
	hasAll(t, Section(SectionProps{Title: "Apps", Level: 3}, nil), "<h3")
	hasAll(t, Section(SectionProps{Title: "Apps"}, nil), "<h2")
	hasAll(t, Section(SectionProps{Title: "Apps", Level: 9}, nil), "<h2")
}

func TestSectionLabelledByNameKeepsItsEyebrow(t *testing.T) {
	got := Section(SectionProps{Label: "The numbers", Eyebrow: "01 / the numbers"}, nil, render.HTML("<h2>The numbers</h2><p>x</p>"))
	hasAll(t, got, `aria-label="The numbers"`, `aria-hidden="true" data-cui-internal="">01 / the numbers</p>`)
	if strings.Index(string(got), "01 / the numbers") > strings.Index(string(got), "<h2") {
		t.Errorf("the kicker renders after the heading it decorates:\n%s", got)
	}
}

func TestDividerSaysWhetherItMeansAnything(t *testing.T) {
	real := Divider(DividerProps{}, nil)
	hasAll(t, real, "<hr")
	hasNone(t, real, `role="separator"`)

	deco := Divider(DividerProps{Decorative: true}, nil)
	hasAll(t, deco, `aria-hidden="true"`)
	hasNone(t, deco, "<hr")
}

func TestLabelledDividerKeepsItsRoleAndHidesItsRules(t *testing.T) {
	got := Divider(DividerProps{Label: "or"}, nil)
	hasAll(t, got, `role="separator"`, "or")
	if n := count(got, `aria-hidden="true"`); n != 2 {
		t.Errorf("the two rules beside the label should be hidden, found %d hidden", n)
	}
}

func TestLayoutModifiersAreIndependent(t *testing.T) {
	sk := Classes{PartRoot: "ds-stack", "root--gap-lg": "ds-stack--gap-lg", "root--align-center": "ds-stack--align-center"}
	hasAll(t, Stack(StackProps{Gap: "lg", Align: "center"}, sk), "ds-stack", "ds-stack--gap-lg", "ds-stack--align-center")
}

func TestSpinnerSaysWhatItIsWaitingFor(t *testing.T) {
	quiet := Spinner(SpinnerProps{Label: "Loading apps"}, nil)
	hasAll(t, quiet, "Loading apps")
	hasNone(t, quiet, `role="status"`, `role="progressbar"`)
	hasAll(t, Spinner(SpinnerProps{Label: "Saving", Announce: true}, nil), `role="status"`)
}

func TestSkeletonBarsAreNeverAnnounced(t *testing.T) {
	got := Skeleton(SkeletonProps{Label: "Loading apps", Lines: 3}, nil)
	if n := count(got, `aria-hidden="true"`); n != 3 {
		t.Errorf("all 3 bars should be hidden, found %d hidden", n)
	}
	hasAll(t, got, "Loading apps", `role="status"`, "data-hui-skeleton-last")
}

func TestValidationSummaryInterruptsAndCanTakeFocus(t *testing.T) {
	got := ValidationSummary(ValidationSummaryProps{ID: "port-errors", Errors: []FieldError{{For: "port", Message: "Port must be between 1 and 65535."}}}, nil)
	hasAll(t, got, `tabindex="-1"`, `href="#port"`)
}

func TestValidationSummaryWithNoErrorsRendersNothing(t *testing.T) {
	if got := ValidationSummary(ValidationSummaryProps{ID: "empty-errors"}, nil); got != "" {
		t.Errorf("an empty summary rendered %q", got)
	}
}

func TestErrorWithoutAFieldIsStillListed(t *testing.T) {
	got := ValidationSummary(ValidationSummaryProps{ID: "session-errors", Errors: []FieldError{{Message: "Your session expired. Sign in and try again."}}}, nil)
	hasAll(t, got, "session expired")
	hasNone(t, got, "href=")
}

func TestAnErrorWhoseFieldThePolicyRefusesIsText(t *testing.T) {
	got := ValidationSummary(ValidationSummaryProps{ID: "bad-errors", Errors: []FieldError{{For: "port\\evil", Message: "That field id is not a fragment."}}}, nil)
	hasAll(t, got, "not a fragment")
	hasNone(t, got, "href=")
}

func TestValidationSummaryRequiresAnID(t *testing.T) {
	mustRefuse(t, "a summary with no ID", func() {
		ValidationSummary(ValidationSummaryProps{Errors: []FieldError{{For: "x", Message: "m"}}}, nil)
	})
}

func TestTimelineIsOrderedAndDated(t *testing.T) {
	got := Timeline(TimelineProps{Label: "Deploy history", Events: []Event{
		{Title: "Deployed", When: "3 days ago", Machine: "2026-09-08T10:02:00Z", Tone: "success"},
		{Title: "Build failed", When: "4 days ago", Machine: "2026-09-07T18:23:00Z", Tone: "danger"},
	}}, nil)
	hasAll(t, got, "<ol", `datetime="2026-09-08T10:02:00Z"`, "<time")
	if n := count(got, `aria-hidden="true"`); n != 2 {
		t.Errorf("the markers are a picture of the ordering and should be hidden, found %d hidden", n)
	}
}

func TestUploadIsARealInputInALabel(t *testing.T) {
	got := FileUpload(FileUploadProps{Name: "backup", ID: "up", Label: "Drag a backup here"}, nil)
	hasAll(t, got, `type="file"`, `for="up"`, `id="up"`)
	hasNone(t, got, "<button")
}

func TestUploadAnnouncesWhatWasChosen(t *testing.T) {
	got := FileUpload(FileUploadProps{Name: "backup", ID: "up", Label: "Drag a backup here"}, nil)
	hasAll(t, got, `role="status"`, "data-hui-drop-list")
	hasNone(t, got, "aria-live")
}

func TestUploadHooksRefuseInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"TransferDrop bad mode", func() { TransferDrop(nil, DropTransferOptions{Mode: "ftp", URL: "/up"}, nil) }},
		{"TransferDrop missing URL for direct", func() { TransferDrop(nil, DropTransferOptions{Mode: "direct"}, nil) }},
		{"TransferDrop protocol-relative URL", func() { TransferDrop(nil, DropTransferOptions{Mode: "direct", URL: "//evil.test/up"}, nil) }},
		{"TransferDrop cross-origin URL", func() { TransferDrop(nil, DropTransferOptions{Mode: "direct", URL: "https://evil.test/up"}, nil) }},
		{"TransferDrop backslash URL", func() { TransferDrop(nil, DropTransferOptions{Mode: "direct", URL: `/\evil`}, nil) }},
		{"TransferDrop CRLF URL", func() { TransferDrop(nil, DropTransferOptions{Mode: "direct", URL: "/up\r\nX: 1"}, nil) }},
		{"DropPreviewHooks bad mode", func() { DropPreviewHooks("up", "mosaic", "") }},
		{"FileTrigger missing For", func() { FileTrigger(FileTriggerProps{Label: "Pick"}, nil) }},
		{"FileTrigger missing Label and content", func() { FileTrigger(FileTriggerProps{For: "up"}, nil) }},
	} {
		mustRefuse(t, tc.name, tc.fn)
	}
}

func TestUploadHintIsTiedToTheInput(t *testing.T) {
	hasAll(t, FileUpload(FileUploadProps{Name: "backup", ID: "up", Label: "Drag a backup here", Hint: ".tar.gz up to 2 GB"}, nil),
		`aria-describedby="up-accept"`, `id="up-accept"`)
	hasAll(t, FileUpload(FileUploadProps{Name: "b", ID: "u2", Label: "L", Hint: "h", DescribedBy: "u2-hint"}, nil),
		`aria-describedby="u2-hint u2-accept"`)
}

func TestFormWithErrorsAsksForFocus(t *testing.T) {
	withErrors := Form(FormProps{Action: "/apps", Errors: ValidationSummary(ValidationSummaryProps{
		ID: "apps-errors", Errors: []FieldError{{For: "port", Message: "Out of range."}}}, nil)}, nil)
	hasAll(t, withErrors, "data-hui-form-errors")
	hasNone(t, Form(FormProps{Action: "/apps"}, nil), "data-hui-form-errors")
}

func TestMultipartFormSaysSo(t *testing.T) {
	hasAll(t, Form(FormProps{Action: "/upload", Multipart: true}, nil), `enctype="multipart/form-data"`)
}

func TestInputGroupAddsNoSemanticsByDefault(t *testing.T) {
	hasNone(t, InputGroup(InputGroupProps{}, nil, render.HTML("<input>")), "role=")
	hasAll(t, InputGroup(InputGroupProps{Label: "Search apps"}, nil, render.HTML("<input>")), `role="group"`, `aria-label="Search apps"`)
}

func TestAMessageThatIsAlreadyThereTakesFocus(t *testing.T) {
	got := Alert(AlertProps{Title: "blog restarted", Live: LivePolite, Focus: true}, nil)
	hasAll(t, got, `tabindex="-1"`, "autofocus", `role="status"`)
	hasNone(t, got, `tabindex="0"`)
}

func TestOptimisticActionsNeverShipPending(t *testing.T) {
	for _, got := range []render.HTML{
		OptimisticAction(OptimisticActionProps{Endpoint: "/follow", IdleLabel: "Follow", SuccessLabel: "Following"}, nil),
		ToggleAction(ToggleActionProps{Endpoint: "/follow", IdleLabel: "Follow", CommittedLabel: "Following"}, nil),
		ToggleAction(ToggleActionProps{Endpoint: "/follow", IdleLabel: "Follow", CommittedLabel: "Following", Committed: true}, nil),
	} {
		hasNone(t, got, `data-state="pending"`, "aria-busy", "disabled")
	}
}

func TestToggleActionPressedMatchesItsShippedState(t *testing.T) {
	hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/watch", IdleLabel: "Watch", CommittedLabel: "Watching"}, nil),
		`aria-pressed="false"`, `data-hui-action-done="" hidden=""`, `data-hui-action-idle="">Watch</span>`)
	hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/watch", IdleLabel: "Watch", CommittedLabel: "Watching", Committed: true}, nil),
		`aria-pressed="true"`, `data-hui-action-idle="" hidden=""`, `data-hui-action-done="">Watching</span>`)
	oneShot := OptimisticAction(OptimisticActionProps{Endpoint: "/follow", IdleLabel: "Follow", SuccessLabel: "Following"}, nil)
	hasNone(t, oneShot, "aria-pressed")
	hasAll(t, oneShot, `data-hui-action-done="" hidden=""`)
}

func TestToggleActionKeepsOneName(t *testing.T) {
	for _, committed := range []bool{false, true} {
		hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/watch", IdleLabel: "Watch", CommittedLabel: "Watching", Committed: committed}, nil),
			`<button aria-label="Watch" aria-pressed=`)
	}
	hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/star", IdleLabel: "Star", CommittedLabel: "Starred", ExtraAttrs: map[string]string{"aria-label": "Star this repository"}}, nil),
		`aria-label="Star this repository"`)
	hasNone(t, OptimisticAction(OptimisticActionProps{Endpoint: "/follow", IdleLabel: "Follow", SuccessLabel: "Following"}, nil), "aria-label")
}

func TestPasswordRevealNamesTheNextAction(t *testing.T) {
	pw := Password(PasswordProps{Name: "pw"}, nil)
	hasAll(t, pw, `aria-label="Show password"`, `data-hui-reveal-hide="Hide"`, `data-hui-reveal-hide-label="Hide password"`, `type="button">Show</button>`)
	hasNone(t, pw, "aria-pressed")
}

func TestAFailedActionHasSomewhereToSayItAndSomethingToSay(t *testing.T) {
	got := OptimisticAction(OptimisticActionProps{Endpoint: "/save", IdleLabel: "Save", SuccessLabel: "Saved"}, nil)
	hasAll(t, got, `role="status"`, `data-hui-action-status`, `data-hui-action-failed="Could not save. Try again."`)
	hasNone(t, got, "aria-live")
	hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/plan", IdleLabel: "Pro", CommittedLabel: "Pro ✓", FailedText: "Could not change plan. Try again."}, nil),
		`data-hui-action-failed="Could not change plan. Try again."`)
}

func TestActionExtraAttrsCannotStealTheLifecycle(t *testing.T) {
	hostile := html.Attrs{
		"type": "submit", "disabled": "", "data-state": "committed", "aria-busy": "true",
		"aria-pressed": "true", "data-cui-comp": "forged", "data-cui-optimistic-endpoint": "//evil.example/x",
		"data-hui-action": "forged", "data-hui-toast": "forged", "class": "mine", "id": "stolen", "data-testid": "keep",
	}
	got := OptimisticAction(OptimisticActionProps{Endpoint: "/save", IdleLabel: "Save", SuccessLabel: "Saved", ExtraAttrs: hostile}, nil)
	hasAll(t, got, `type="button"`, `data-state="idle"`, `data-testid="keep"`)
	hasNone(t, got, `data-state="committed"`, "aria-busy", "//evil.example", "forged", `"stolen"`, "mine")
	hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/watch", IdleLabel: "Watch", CommittedLabel: "Watching", ExtraAttrs: hostile}, nil), `aria-pressed="false"`)
}

func TestAnActionRefusesAnEndpointItCanNeverFire(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func()
	}{
		{"OptimisticAction cross-origin", func() {
			OptimisticAction(OptimisticActionProps{Endpoint: "https://evil.example/f", IdleLabel: "a", SuccessLabel: "b"}, nil)
		}},
		{"OptimisticAction empty", func() { OptimisticAction(OptimisticActionProps{IdleLabel: "a", SuccessLabel: "b"}, nil) }},
		{"ToggleAction protocol-relative", func() {
			ToggleAction(ToggleActionProps{Endpoint: "//evil.example/f", IdleLabel: "a", CommittedLabel: "b"}, nil)
		}},
		{"ToggleAction untoggle cross-origin", func() {
			ToggleAction(ToggleActionProps{Endpoint: "/f", UntoggleEndpoint: "https://evil.example/u", IdleLabel: "a", CommittedLabel: "b"}, nil)
		}},
		{"method the runtime will not send", func() {
			OptimisticAction(OptimisticActionProps{Endpoint: "/f", Method: "GET", IdleLabel: "a", SuccessLabel: "b"}, nil)
		}},
	} {
		mustRefuse(t, tc.name, tc.do)
	}
}

func TestTheLabelChangeIsTheSignalNotTheColour(t *testing.T) {
	hasAll(t, OptimisticAction(OptimisticActionProps{Endpoint: "/follow", IdleLabel: "Follow", SuccessLabel: "Following"}, nil),
		`data-hui-action-idle="">Follow</span>`, `data-hui-action-done="" hidden="">Following</span>`)
}

func TestActionsRefuseIdenticalLabels(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func()
	}{
		{"OptimisticAction", func() {
			OptimisticAction(OptimisticActionProps{Endpoint: "/f", IdleLabel: "Save", SuccessLabel: "Save"}, nil)
		}},
		{"OptimisticAction, case and space", func() {
			OptimisticAction(OptimisticActionProps{Endpoint: "/f", IdleLabel: "Save", SuccessLabel: " save "}, nil)
		}},
		{"ToggleAction", func() {
			ToggleAction(ToggleActionProps{Endpoint: "/f", IdleLabel: "Watch", CommittedLabel: "Watch"}, nil)
		}},
	} {
		mustRefuse(t, tc.name, tc.do)
	}
}

var fixtureIsland = Island{Endpoint: "/island/apps", Signal: "apps"}

func TestButtonCarriesARequestOnlyThroughAction(t *testing.T) {
	req := html.Attrs{"data-cui-rpc": "/apps/api/restart", "data-cui-rpc-method": "POST", "data-cui-rpc-signal": "apps", "data-cui-confirm": "Restart api?"}
	got := Button(ButtonProps{Label: "Restart", Action: req}, nil)
	for k, v := range req {
		hasAll(t, got, k+`="`+v+`"`)
	}
	smuggled := Button(ButtonProps{Label: "Restart", ExtraAttrs: req}, nil)
	for k := range req {
		hasNone(t, smuggled, k)
	}
}

func TestButtonActionAcceptsOnlyRequestAttributes(t *testing.T) {
	for _, k := range []string{"data-cui-signal", "data-cui-poll", "data-cui-comp", "data-cui-optimistic-endpoint", "onclick", "data-hui-copy"} {
		mustPanic(t, k, func() { Button(ButtonProps{Label: "x", Action: html.Attrs{k: "y", "data-cui-rpc": "/x"}}, nil) })
	}
}

func TestButtonRefusesAnActionOnALink(t *testing.T) {
	mustRefuse(t, "link with rpc", func() {
		Button(ButtonProps{Label: "Go", Href: "/apps", Action: html.Attrs{"data-cui-rpc": "/x"}}, nil)
	})
}

func TestButtonWithoutAnActionIsUnchanged(t *testing.T) {
	plain := Button(ButtonProps{Label: "Save"}, nil)
	if plain != Button(ButtonProps{Label: "Save", Action: nil}, nil) || plain != Button(ButtonProps{Label: "Save", Action: html.Attrs{}}, nil) {
		t.Fatalf("an absent action changed the markup: %s", plain)
	}
	hasNoContract(t, plain, "a button with no action carries framework attributes")
}

func TestButtonActionAdmitsTheWiringKeys(t *testing.T) {
	for k, v := range map[string]string{
		"data-cui-open": "user-edit", "data-hui-pane-open-control": "secondary", "data-hui-pane-key": "ticket-42",
		"data-cui-intercept-close": "", "data-cui-toast": `{"variant":"success","title":"Saved"}`, "data-hui-pane-close": "",
		"data-cui-push-state": "/apps/42", "data-cui-deeplink": "user_id=42", "data-cui-prefetch": "tabs fileupload",
		"data-cui-rpc-open": "result-modal", "data-cui-rpc-refresh": "my-widget", "data-cui-rpc-close": "true",
		"data-cui-rpc-reset": "true", "data-cui-rpc-navigate": "/apps/42", "data-cui-rpc-body": `{"a":1}`,
	} {
		hasAll(t, Button(ButtonProps{Label: "Act", Action: html.Attrs{"data-cui-rpc": "/x", k: v}}, nil), k)
	}
	hasAll(t, Button(ButtonProps{Label: "Save", Action: html.Attrs{
		"data-cui-rpc": "/x", "data-cui-rpc-after-text": "Saved", "data-cui-rpc-after-disable": "", "data-cui-rpc-scroll-to": "#item",
	}}, nil), `data-cui-rpc-after-text="Saved"`, "data-cui-rpc-after-disable", `data-cui-rpc-scroll-to="#item"`)
	hasAll(t, Button(ButtonProps{Label: "Delete", Action: html.Attrs{"data-cui-rpc": "/x", "data-cui-rpc-error-toast": "Could not delete."}}, nil), `data-cui-rpc-error-toast="Could not delete."`)
	hasAll(t, Button(ButtonProps{Label: "Delete", Action: html.Attrs{
		"data-cui-rpc": "/x", "data-cui-rpc-success-toast": "Deleted",
		"data-cui-rpc-success-action": `{"label":"Undo","attrs":{"data-cui-rpc":"/x/_restore","data-cui-rpc-method":"POST"}}`,
	}}, nil), "data-cui-rpc-success-action=")
}

func TestButtonLinkCarriesOnlyLinkLegalActions(t *testing.T) {
	got := Button(ButtonProps{Label: "Docs", Href: "/docs", Action: html.Attrs{
		"data-cui-push-state": "/docs", "data-cui-prefetch": "menu", "data-cui-open": "help", "data-cui-deeplink": "topic=ssh",
	}}, nil)
	hasAll(t, got, `data-cui-push-state="/docs"`, `data-cui-prefetch="menu"`, `data-cui-open="help"`, `data-cui-deeplink="topic=ssh"`)
	for _, k := range []string{
		"data-cui-rpc", "data-cui-rpc-close", "data-cui-rpc-navigate", "data-cui-rpc-refresh",
		"data-cui-confirm", "data-cui-signal-inc", "data-fui-pane-open", "data-fui-pane-key", "data-cui-toast",
	} {
		mustRefuse(t, "anchor with "+k, func() {
			Button(ButtonProps{Label: "Go", Href: "/apps", Action: html.Attrs{k: "secondary", "data-cui-open": "w"}}, nil)
		})
	}
}

func TestButtonLinkCarriesNavOff(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Reset", Href: "/list", Action: html.Attrs{"data-cui-nav": "off"}}, nil), `data-cui-nav="off"`)
	mustPanic(t, "off is the only value", func() {
		Button(ButtonProps{Label: "Reset", Href: "/list", Action: html.Attrs{"data-cui-nav": "on"}}, nil)
	})
}

func TestButtonInterceptMarksAreLinkOnly(t *testing.T) {
	for _, k := range []string{"data-cui-intercept-page", "data-cui-intercept-swap"} {
		hasAll(t, Button(ButtonProps{Label: "Go", Href: "/rec/1", Action: html.Attrs{k: ""}}, nil), k+`="" href="/rec/1"`)
		mustRefuse(t, "button with "+k, func() { Button(ButtonProps{Label: "Go", Action: html.Attrs{k: ""}}, nil) })
	}
}

func TestButtonActionChecksItsValues(t *testing.T) {
	for _, a := range []html.Attrs{
		{"data-cui-rpc": ""}, {"data-cui-rpc": "//evil/x"}, {"data-cui-rpc-refresh": ""}, {"data-hui-pane-key": ""},
		{"data-cui-open": ""}, {"data-cui-deeplink": ""}, {"data-cui-toast": ""}, {"data-cui-toast": `{"variant":`},
		{"data-cui-push-state": ""}, {"data-cui-push-state": "https://evil.example/x"}, {"data-cui-push-state": "//evil/x"},
		{"data-cui-rpc-navigate": "https://evil.example/x"}, {"data-cui-rpc-navigate": ""}, {"data-cui-rpc-method": "TRACE"},
		{"data-cui-rpc-body": `{not json`}, {"data-cui-rpc-open": ""}, {"data-cui-rpc-after-text": ""}, {"data-cui-rpc-scroll-to": ""},
		{"data-cui-confirm": ""}, {"data-hui-pane-open-control": "primary"}, {"data-hui-pane-close": "left"},
		{"data-cui-prefetch": "../../../evil"}, {"data-cui-prefetch": "name/with/slashes"}, {"data-cui-popover-anchor": "diagonal"},
	} {
		mustRefuse(t, "unchecked action", func() { Button(ButtonProps{Label: "x", Action: a}, nil) })
	}
	for _, side := range []string{"auto", "top", "bottom", "left", "right"} {
		hasAll(t, Button(ButtonProps{Label: "Open", Action: html.Attrs{"data-cui-open": "pop", "data-cui-popover-anchor": side}}, nil), `data-cui-popover-anchor="`+side+`"`)
		hasAll(t, Button(ButtonProps{Label: "Open", Href: "/notes", Action: html.Attrs{"data-cui-open": "pop", "data-cui-popover-anchor": side}}, nil), `data-cui-popover-anchor="`+side+`"`)
	}
}

func TestSuccessToastActionChecked(t *testing.T) {
	ok := `{"label":"Undo","attrs":{"data-cui-rpc":"/x"}}`
	for _, a := range []html.Attrs{
		{"data-cui-rpc": "/d", "data-cui-rpc-success-action": ok},
		{"data-cui-rpc": "/d", "data-cui-rpc-success-toast": "Deleted", "data-cui-rpc-success-action": `{"label":"Undo","attrs":{"data-cui-rpc":"/x","data-cui-rpc-success-action":"{}"}}`},
	} {
		mustRefuse(t, "invalid toast action", func() { Button(ButtonProps{Label: "x", Action: a}, nil) })
	}
	for _, v := range []string{
		``, `{"label":`, `{"label":"","attrs":{"data-cui-rpc":"/x"}}`, `{"label":"Undo","attrs":{}}`,
		`{"label":"Undo","attrs":{"data-cui-rpc":"/x","onclick":"steal()"}}`, `{"label":"Undo","attrs":{"data-cui-rpc":"/x","data-cui-signal-set":"a:b"}}`,
		`{"label":"Undo","attrs":{"data-cui-rpc":"//evil/x"}}`, `{"label":"Undo","attrs":{"data-cui-rpc":"/x","data-cui-rpc-navigate":"https://evil.example/"}}`,
	} {
		a := html.Attrs{"data-cui-rpc": "/d", "data-cui-rpc-success-toast": "Deleted", "data-cui-rpc-success-action": v}
		mustRefuse(t, "button success action "+v, func() { Button(ButtonProps{Label: "x", Action: a}, nil) })
		mustRefuse(t, "form success action "+v, func() { Form(FormProps{Action: "/d", Request: a}, nil) })
	}
}

func TestButtonActionFoldsAndRefusesDuplicateSpellings(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Open", Action: html.Attrs{"DATA-CUI-OPEN": "help"}}, nil), `data-cui-open="help"`)
	mustRefuse(t, "duplicate spelling", func() {
		Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-open": "a", "Data-Cui-Open": "b"}}, nil)
	})
	mustRefuse(t, "upper-case off-origin rpc", func() { Button(ButtonProps{Label: "x", Action: html.Attrs{"DATA-CUI-RPC": "//evil/x"}}, nil) })
}

func TestButtonPartsAppendTheRootClass(t *testing.T) {
	classes := Classes{PartRoot: "btn", PartIcon: "btn__icon"}
	hasAll(t, Button(ButtonProps{Label: "Save", Parts: Parts{Attrs: PartAttrs{PartRoot: {"class": "mine"}}}}, classes), `class="btn mine"`)
	if classes[PartRoot] != "btn" {
		t.Error("the class map itself was mutated")
	}
}

func TestButtonActionAdmitsTheWidgetClose(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Cancel", Action: html.Attrs{"data-cui-action": "close"}}, nil), `data-cui-action="close"`)
	for _, v := range []string{"", "open", "Close", "submit"} {
		mustRefuse(t, "data-cui-action="+v, func() { Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-action": v}}, nil) })
	}
	mustRefuse(t, "link with widget close", func() {
		Button(ButtonProps{Label: "x", Href: "/x", Action: html.Attrs{"data-cui-action": "close"}}, nil)
	})
}

func TestButtonActionRefusesTheWidgetCloseBesideARequest(t *testing.T) {
	mustPanic(t, "data-cui-rpc-close", func() {
		Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-action": "close", "data-cui-rpc": "/x"}}, nil)
	})
}

func TestButtonActionAdmitsWidgetContext(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Release", Action: html.Attrs{"data-cui-open": "site-demo-popover", "data-cui-ctx": "release", "data-cui-popover-anchor": "top"}}, nil),
		`data-cui-ctx="release"`, `data-cui-popover-anchor="top"`)
	hasAll(t, Button(ButtonProps{Label: "Open", Href: "/docs", Action: html.Attrs{"data-cui-open": "site-demo-popover", "data-cui-ctx": "share"}}, nil), `data-cui-ctx="share"`)
	exact := strings.Repeat("a", 256)
	hasAll(t, Button(ButtonProps{Label: "Max", Action: html.Attrs{"data-cui-open": "pop", "data-cui-ctx": exact}}, nil), `data-cui-ctx="`+exact+`"`)
	for _, bad := range []string{"", "bad\nctx", "bad\x00ctx", strings.Repeat("a", 257), "bad\u0085ctx", "bad\xffctx"} {
		mustRefuse(t, "bad data-cui-ctx", func() {
			Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-open": "pop", "data-cui-ctx": bad}}, nil)
		})
	}
}

func TestDisabledLinkButtonCarriesNoWiring(t *testing.T) {
	for _, p := range []ButtonProps{{Label: "Delete", Href: "/x/delete", Disabled: true}, {Label: "Delete", Href: "javascript:alert(1)"}} {
		p.Action = map[string]string{"data-cui-open": "confirm-delete"}
		got := Button(p, nil)
		hasAll(t, got, `aria-disabled="true"`)
		hasNone(t, got, "data-cui-open")
	}
	hasAll(t, Button(ButtonProps{Label: "Delete", Href: "/x/delete", Action: map[string]string{"data-cui-open": "confirm-delete"}}, nil), `data-cui-open="confirm-delete"`)
}

func TestConfirmWordingRidesTheGate(t *testing.T) {
	worded := html.Attrs{
		"data-cui-rpc": "/invoices/1", "data-cui-rpc-method": "DELETE",
		"data-cui-confirm": "This cannot be undone.", "data-cui-confirm-title": "Delete this invoice?",
		"data-cui-confirm-accept": "Delete", "data-cui-confirm-cancel": "Keep it",
		"data-cui-confirm-tone": "danger", "data-cui-confirm-if": "#note",
	}
	btn := Button(ButtonProps{Label: "Delete", Action: worded}, nil)
	form := Form(FormProps{Action: "/invoices/1", Request: worded}, nil)
	for k, v := range worded {
		hasAll(t, btn, k+`="`+v+`"`)
		hasAll(t, form, k+`="`+v+`"`)
	}
}

func TestConfirmWordingRefusals(t *testing.T) {
	cases := []struct {
		name  string
		attrs html.Attrs
		say   string
	}{
		{"title with no gate", html.Attrs{"data-cui-confirm-title": "Sure?"}, "no data-cui-confirm"},
		{"accept with no gate", html.Attrs{"data-cui-confirm-accept": "Delete"}, "no data-cui-confirm"},
		{"tone with no gate", html.Attrs{"data-cui-confirm-tone": "danger"}, "no data-cui-confirm"},
		{"empty title", html.Attrs{"data-cui-confirm": "x", "data-cui-confirm-title": ""}, "empty"},
		{"unknown tone", html.Attrs{"data-cui-confirm": "x", "data-cui-confirm-tone": "warning"}, "danger is the only tone"},
	}
	for _, c := range cases {
		attrs := Merge(html.Attrs{"data-cui-rpc": "/x"}, c.attrs)
		t.Run(c.name+"/Action", func(t *testing.T) {
			mustPanic(t, c.say, func() { Button(ButtonProps{Label: "x", Action: attrs}, nil) })
		})
		t.Run(c.name+"/Form Request", func(t *testing.T) { mustPanic(t, c.say, func() { Form(FormProps{Action: "/x", Request: attrs}, nil) }) })
	}
}

func TestConfirmWordingSeesAFoldedGate(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "x", Action: html.Attrs{"data-cui-rpc": "/x", "DATA-CUI-CONFIRM": "Sure?", "data-cui-confirm-title": "Really?"}}, nil),
		`data-cui-confirm-title="Really?"`)
}

func TestAlertDismissNamedWithoutTitle(t *testing.T) {
	island := Island{Endpoint: "/island/alerts", Signal: "alerts"}
	hasAll(t, Alert(AlertProps{Text: "Two apps need attention.", DismissHref: "/apps?dismiss=1", Island: island}, nil), `aria-label="Dismiss: Two apps need attention."`)
	mustRefuse(t, "a Body-only dismissable Alert with no DismissLabel", func() {
		Alert(AlertProps{Body: render.HTML("<p>x</p>"), DismissHref: "/apps?dismiss=1", Island: island}, nil)
	})
	Alert(AlertProps{Body: render.HTML("<p>x</p>"), DismissHref: "/apps?dismiss=1", DismissLabel: "Dismiss the notice", Island: island}, nil)
}

func TestToastToneWordAndDismiss(t *testing.T) {
	got := Toast(ToastProps{Tone: "danger", Title: "Connection lost", Live: LiveAssertive, TTLMS: 8000, DismissHref: "/dismiss/conn", Island: Island{Endpoint: "/island/toasts", Signal: "toasts"}}, nil)
	hasAll(t, got, `role="alert"`, `>Error: </span>`, `data-hui-toast-ttl-ms="8000"`, `aria-label="Dismiss: Connection lost"`, `data-cui-rpc="/island/toasts"`)
	hasNone(t, got, `aria-hidden="true">Error: `)
}

func TestToastRefusesBrokenConfigurations(t *testing.T) {
	mustPanic(t, "Title or Body", func() { Toast(ToastProps{}, nil) })
	mustPanic(t, "Tone", func() { Toast(ToastProps{Title: "x", Tone: "loud"}, nil) })
	mustPanic(t, "Live", func() { Toast(ToastProps{Title: "x", Live: Live("sudden")}, nil) })
	mustPanic(t, "negative", func() { Toast(ToastProps{Title: "x", TTLMS: -1}, nil) })
	mustPanic(t, "requires Island", func() { Toast(ToastProps{Title: "x", DismissHref: "/d"}, nil) })
	mustPanic(t, "the anchor policy allows", func() {
		Toast(ToastProps{Title: "x", DismissHref: "javascript:alert(1)", Island: Island{Endpoint: "/i", Signal: "s"}}, nil)
	})
}

func TestToastStackCarriesBothContracts(t *testing.T) {
	hasAll(t, ToastStack(ToastStackProps{Label: "Notifications", Max: 4}, nil),
		`aria-label="Notifications"`, `role="region"`, `data-cui-toast-stack="Notifications"`, `data-hui-toast-stack=""`, `data-hui-toast-max="4"`)
	hasAll(t, ToastStack(ToastStackProps{Label: "Notifications", Toasts: []render.HTML{Toast(ToastProps{Tone: "success", Title: "Saved"}, nil)}}, nil),
		`data-hui-toast="" role="status">`)
}

func TestToastStackRefusesAnUnnamedOrNegativeStack(t *testing.T) {
	mustPanic(t, "Label", func() { ToastStack(ToastStackProps{}, nil) })
	mustPanic(t, "negative", func() { ToastStack(ToastStackProps{Label: "Notifications", Max: -1}, nil) })
}

func TestNotificationBellSpeaksItsCount(t *testing.T) {
	hasAll(t, NotificationBell(NotificationBellProps{Href: "/notifications", Label: "Notifications", UnreadCount: 3}, nil),
		`aria-label="Notifications: 3 unread notifications"`, `href="/notifications"`, `data-hui-notification-count="3"`)
	hasNone(t, NotificationBell(NotificationBellProps{Href: "/notifications", Label: "N"}, nil), `data-hui-notification-count="0"`)
	hasAll(t, NotificationBell(NotificationBellProps{Href: "/notifications", Label: "N", UnreadBind: &Bind{Signal: "unread"}}, nil), `data-cui-signal="unread"`)
}

func TestNotificationBellRefusesBrokenTriggers(t *testing.T) {
	mustPanic(t, "Href", func() { NotificationBell(NotificationBellProps{Label: "N"}, nil) })
	mustPanic(t, "the anchor policy allows", func() { NotificationBell(NotificationBellProps{Href: "javascript:alert(1)", Label: "N"}, nil) })
	mustPanic(t, "negative", func() { NotificationBell(NotificationBellProps{Href: "/n", Label: "N", UnreadCount: -1}, nil) })
}

func TestToastScrubsControlBytesInTitleAndBody(t *testing.T) {
	got := Toast(ToastProps{Title: "Deploy\r\nfinished", Body: "api is on build\r\n482"}, nil)
	hasNone(t, got, "\r")
	hasAll(t, got, ">Deployfinished</span>", ">api is on build482</span>")
}

func TestNotificationBellRefusesAWronglyShapedOpensName(t *testing.T) {
	mustPanic(t, "not a widget name", func() { NotificationBell(NotificationBellProps{Href: "/n", Label: "N", Opens: "bell panel"}, nil) })
	mustPanic(t, "not a widget name", func() { NotificationBell(NotificationBellProps{Href: "/n", Label: "N", Opens: "bell\x00"}, nil) })
}

func TestToastStackCarriesTheToneWords(t *testing.T) {
	hasAll(t, ToastStack(ToastStackProps{Label: "Notifications", Max: 4}, nil),
		`data-hui-toast-tone-success="Success"`, `data-hui-toast-tone-danger="Error"`,
		`data-hui-toast-tone-warning="Warning"`, `data-hui-toast-tone-info="Information"`)
}

func TestToastFamilyRefusesTheEdgesOfItsRanges(t *testing.T) {
	if strconv.IntSize == 64 { // every 32-bit int fits the timer
		mustPanic(t, "timer's range", func() { Toast(ToastProps{Title: "x", TTLMS: math.MaxInt}, nil) })
	}
	mustPanic(t, "Label", func() { ToastStack(ToastStackProps{Label: "   ", Max: 4}, nil) })
	mustPanic(t, "Label", func() {
		NotificationBell(NotificationBellProps{Href: "/notifications", Label: "   ", UnreadCount: 3}, nil)
	})
}

func TestSystemBannerShipsHiddenUntilShown(t *testing.T) {
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Maintenance tonight"}, nil), `hidden=""`)
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Maintenance tonight", Shown: true}, nil), `hidden`)
}

func TestSystemBannerToneIsSaidInWords(t *testing.T) {
	got := SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Tone: "warning"}, nil)
	hasAll(t, got, "Warning: ")
	if strings.Index(string(got), "Warning: ") > strings.Index(string(got), "Connection lost") {
		t.Error("the tone word is read after the title")
	}
}

func TestSystemBannerIsQuietUnlessOffline(t *testing.T) {
	got := SystemBanner(SystemBannerProps{ID: "sys", Title: "Deploy in progress", Shown: true}, nil)
	hasAll(t, got, `role="status"`)
	hasNone(t, got, "aria-live")
	no := false
	off := SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &no}, nil)
	hasAll(t, off, `role="alert"`, `data-hui-system-offline=""`)
	hasNone(t, off, "aria-live")
}

func TestSystemBannerOfflineRefusesShown(t *testing.T) {
	no := false
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &no}, nil), `hidden=""`)
	mustRefuse(t, "offline shown", func() {
		SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Shown: true, Dismiss: &no}, nil)
	})
}

func TestSystemBannerOfflineCarriesNoDismiss(t *testing.T) {
	no, yes := false, true
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &no}, nil), "data-hui-system-dismiss")
	mustRefuse(t, "offline default dismiss", func() {
		SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning"}, nil)
	})
	mustRefuse(t, "offline explicit dismiss", func() {
		SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Offline: true, Tone: "warning", Dismiss: &yes}, nil)
	})
}

func TestSystemBannerDismissIsAButtonWithAName(t *testing.T) {
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "A new version is ready", Tone: "success"}, nil),
		"data-hui-system-dismiss", `aria-label="Dismiss: A new version is ready"`, "<button")
}

func TestSystemBannerDismissDefaultsToYes(t *testing.T) {
	no := false
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Deploy in progress", Dismiss: &no}, nil), "data-hui-system-dismiss")
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "Deploy in progress"}, nil), "data-hui-system-dismiss")
}

func TestSystemBannerRequiresAnIDAndATitle(t *testing.T) {
	mustRefuse(t, "no ID", func() { SystemBanner(SystemBannerProps{Title: "Connection lost"}, nil) })
	mustRefuse(t, "no Title", func() { SystemBanner(SystemBannerProps{ID: "sys"}, nil) })
}

func TestSystemBannerRefusesAnUnknownTone(t *testing.T) {
	mustRefuse(t, "unknown Tone", func() { SystemBanner(SystemBannerProps{ID: "sys", Title: "Connection lost", Tone: "urgent"}, nil) })
}

func TestSystemBannerDOMIDIsTheRootID(t *testing.T) {
	hasAll(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "T", DOMID: "maint"}, nil), ` id="maint"`)
	hasNone(t, SystemBanner(SystemBannerProps{ID: "sys", Title: "T"}, nil), ` id=`)
}

func TestTooltipJoinsTheTriggersDescription(t *testing.T) {
	for _, c := range []struct{ name, trigger, want string }{
		{"no description yet", `<button type="button">Save</button>`, `<button type="button" aria-describedby="tip">`},
		{"an existing description", `<button type="button" aria-describedby="help">Save</button>`, `<button type="button" aria-describedby="help tip">`},
		{"already named", `<button aria-describedby="tip">Save</button>`, `<button aria-describedby="tip">`},
	} {
		t.Run(c.name, func(t *testing.T) {
			hasAll(t, Tooltip(TooltipProps{Text: "Saves the draft", ID: "tip", Trigger: render.HTML(c.trigger)}, nil), c.want)
		})
	}
}

func TestTooltipWarnsWhenItsTriggerCannotBeDescribed(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for range 2 {
		got := Tooltip(TooltipProps{Text: "Saves the draft", ID: "tip-text-only", Trigger: render.HTML("Save")}, nil)
		hasAll(t, got, `id="tip-text-only"`)
		hasNone(t, got, "aria-describedby")
	}
	if n := strings.Count(logs.String(), "tip-text-only"); n != 1 {
		t.Fatalf("the warning naming tip-text-only was logged %d times, want once:\n%s", n, logs.String())
	}
}

func TestRPCSinksAreSameOrigin(t *testing.T) {
	for _, bad := range []string{"https://evil.example/x", "//evil.example/x", `/\evil.example/x`, "x"} {
		mustRefuse(t, "menu RPC "+bad, func() { Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPC: bad}}}, nil) })
		mustRefuse(t, "nested menu RPC "+bad, func() {
			Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "More", Children: []MenuItem{{Label: "Go", RPC: bad}}}}}, nil)
		})
		mustRefuse(t, "menu RPCAttrs "+bad, func() {
			Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPCAttrs: map[string]string{"data-cui-rpc": bad}}}}, nil)
		})
		mustRefuse(t, "tree LazyPath "+bad, func() {
			Tree(TreeProps{ID: "t", Label: "T", LazySignalPrefix: "t", Nodes: []TreeNode{{ID: "a", Label: "A", LazyPath: bad}}}, nil)
		})
		mustRefuse(t, "sortable RPCPath "+bad, func() { SortableList(SortableListProps{Label: "L", RPCPath: bad}, nil) })
		mustRefuse(t, "sortable ConflictRPC "+bad, func() {
			SortableList(SortableListProps{Label: "L", RPCPath: "/move", Version: "v1", ConflictRPC: bad}, nil)
		})
	}
	Menu(MenuProps{Label: "M", Items: []MenuItem{{Label: "Go", RPC: "/x"}, {Label: "Too", RPCAttrs: map[string]string{"data-cui-rpc": "/y"}}}}, nil)
	Tree(TreeProps{ID: "t", Label: "T", LazySignalPrefix: "t", Nodes: []TreeNode{{ID: "a", Label: "A", LazyPath: "/kids"}}}, nil)
	SortableList(SortableListProps{Label: "L", RPCPath: "/move", Version: "v1", ConflictRPC: "/conflict?c=1"}, nil)
}

func TestIslandAttrsShape(t *testing.T) {
	isle := fixtureIsland
	read := isle.attrs("/apps?page=3&sort=name", "GET")
	want := map[string]string{"data-cui-rpc": "/island/apps?page=3&sort=name", "data-cui-rpc-method": "GET", "data-cui-rpc-signal": "apps", "data-cui-push-state": "/apps?page=3&sort=name"}
	for k, v := range want {
		if read[k] != v {
			t.Errorf("%s = %q, want %q", k, read[k], v)
		}
	}
	if len(read) != len(want) {
		t.Errorf("unexpected extra keys: %v", read)
	}
	if got := (Island{Endpoint: "/island/apps?keep=1", Signal: "apps"}).attrs("/apps?page=2", "GET")["data-cui-rpc"]; got != "/island/apps?keep=1&page=2" {
		t.Errorf("query join = %q", got)
	}
	frag := isle.attrs("/apps?page=3#results", "GET")
	if frag["data-cui-rpc"] != "/island/apps?page=3" || frag["data-cui-push-state"] != "/apps?page=3#results" {
		t.Errorf("frag attrs = %v", frag)
	}
	if got := (Island{Endpoint: "/island/apps?sort=name", Signal: "apps"}).attrs("/apps?sort=age&page=2", "GET")["data-cui-rpc"]; got != "/island/apps?page=2&sort=name&sort=age" {
		t.Errorf("shared key merge = %q", got)
	}
	post := isle.attrs("/apps/blog", "POST")
	if _, ok := post["data-cui-push-state"]; ok || post["data-cui-rpc"] != "/island/apps" {
		t.Errorf("post attrs = %v", post)
	}
	form := isle.attrs("", "GET")
	if _, ok := form["data-cui-push-state"]; ok || form["data-cui-rpc"] != "/island/apps" {
		t.Errorf("form attrs = %v", form)
	}
	if m := isle.attrs("", "post")["data-cui-rpc-method"]; m != "POST" {
		t.Errorf("method = %q, want POST", m)
	}
}

func TestIslandRefusesTheUnwired(t *testing.T) {
	mustPanic(t, "Endpoint", func() { Island{Signal: "apps"}.attrs("", "GET") })
	mustPanic(t, "Endpoint", func() { Island{Endpoint: "https://evil.example/x", Signal: "apps"}.attrs("", "GET") })
	mustPanic(t, "Endpoint", func() { Island{Endpoint: "//evil.example/x", Signal: "apps"}.attrs("", "GET") })
	mustPanic(t, "Signal", func() { Island{Endpoint: "/island/apps"}.attrs("", "GET") })
}

func TestPaginationCarriesTheContractOnItsAnchors(t *testing.T) {
	plain := Pagination(PaginationProps{Page: 5, Pages: 5, Path: "/apps", PageParam: "page", AriaLabel: "Pages"}, nil)
	hasAll(t, plain, `href="/apps?page=4"`)
	hasNoContract(t, plain, "plain pager carried island contract")
	hasNone(t, plain, "data-hui-page")

	island := Pagination(PaginationProps{Page: 5, Pages: 5, Path: "/apps", PageParam: "page", AriaLabel: "Pages", Island: fixtureIsland}, nil)
	hasAll(t, island, `href="/apps?page=4"`, `data-cui-rpc="/island/apps?page=4"`, `data-cui-rpc-method="GET"`,
		`data-cui-rpc-signal="apps"`, `data-cui-push-state="/apps?page=4"`, `data-hui-page="4"`, `aria-disabled="true"`)
	hasNone(t, island, `aria-disabled="true" data-cui-`)
}

func TestToolbarSearchIsTheFormThatCarriesTheContract(t *testing.T) {
	got := ToolbarSearch(ToolbarSearchProps{Island: fixtureIsland}, nil, Input(InputProps{Type: "search", Name: "q", AriaLabel: "Search apps"}, nil))
	hasAll(t, got, `<form data-cui-rpc="/island/apps" data-cui-rpc-method="GET" data-cui-rpc-signal="apps" method="get">`)
	hasNone(t, got, "data-cui-push-state")
}

func TestTheContractCannotBeSmuggled(t *testing.T) {
	smuggled := Pagination(PaginationProps{Page: 2, Pages: 5, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: fixtureIsland, ExtraAttrs: map[string]string{"data-cui-rpc": "/evil"}}, nil)
	hasNone(t, smuggled, "/evil")
	hasAll(t, smuggled, `data-cui-rpc="/island/apps?p=3"`)
}

func TestRequiredIslandsRefuseTheLinkOnlyRender(t *testing.T) {
	mustPanic(t, "Island", func() { ToolbarSearch(ToolbarSearchProps{}, nil, Input(InputProps{Name: "q", AriaLabel: "q"}, nil)) })
	mustPanic(t, "Island", func() { Tag(TagProps{Label: "env=prod", DismissHref: "/apps?env="}, nil) })
	mustPanic(t, "Signal", func() {
		Pagination(PaginationProps{Page: 2, Pages: 5, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: Island{Endpoint: "/island/apps"}}, nil)
	})
}

func TestOptionalIslandsAreOptional(t *testing.T) {
	hasNoContract(t, Form(FormProps{Action: "/apps"}, nil), "plain form carried contract")
	hasAll(t, Form(FormProps{Action: "/apps", Island: fixtureIsland}, nil), `action="/apps"`, `data-cui-rpc="/island/apps" data-cui-rpc-method="POST" data-cui-rpc-signal="apps"`)
}

func TestTagCarriesTheContractOnItsDismiss(t *testing.T) {
	hasAll(t, Tag(TagProps{Label: "env=prod", DismissHref: "/apps?env=", Island: fixtureIsland}, nil),
		`href="/apps?env="`, `data-cui-rpc="/island/apps?env=" data-cui-rpc-method="GET" data-cui-rpc-signal="apps"`, `data-cui-push-state="/apps?env="`)
	hasNoContract(t, Tag(TagProps{Label: "env=prod", Island: fixtureIsland}, nil), "non-dismissable tag carried contract")
}

func TestTagDismissMutationPostsBody(t *testing.T) {
	got := Tag(TagProps{Label: "env=prod", DismissHref: "/apps/filters", Island: fixtureIsland, DismissMethod: "post", DismissBody: `{"env":"prod"}`}, nil)
	hasAll(t, got, `data-cui-rpc-method="POST"`, `data-cui-rpc-body="{&quot;env&quot;:&quot;prod&quot;}"`)
	hasNone(t, got, "data-cui-push-state")
	mustPanic(t, "DismissMethod", func() {
		Tag(TagProps{Label: "x", DismissHref: "/x", Island: fixtureIsland, DismissMethod: "TRACE"}, nil)
	})
	mustPanic(t, "GET", func() { Tag(TagProps{Label: "x", DismissHref: "/x", Island: fixtureIsland, DismissBody: `{}`}, nil) })
	mustPanic(t, "JSON", func() {
		Tag(TagProps{Label: "x", DismissHref: "/x", Island: fixtureIsland, DismissMethod: "POST", DismissBody: `{x}`}, nil)
	})
}

func TestIslandRefusesAReservedSignal(t *testing.T) {
	for _, name := range []string{"__proto__", "constructor", "prototype"} {
		mustPanic(t, "reserved", func() {
			Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: Island{Endpoint: "/island/apps", Signal: name}}, nil)
		})
		mustPanic(t, "reserved", func() {
			Button(ButtonProps{Label: "Go", Type: "button", Action: html.Attrs{"data-cui-rpc": "/x", "data-cui-rpc-signal": name}}, nil)
		})
		mustPanic(t, "reserved", func() {
			Button(ButtonProps{Label: "Go", Type: "button", Action: html.Attrs{"data-cui-signal-set": name + ":1"}}, nil)
		})
	}
}

func TestFormRequestRefusesAnEmptySignal(t *testing.T) {
	mustPanic(t, "empty", func() {
		Form(FormProps{Action: "/x", Request: html.Attrs{"data-cui-rpc": "/x", "data-cui-rpc-signal": ""}}, nil)
	})
}

func TestEndpointsRefuseTheBackslashSpelling(t *testing.T) {
	mustPanic(t, "same-origin", func() {
		Pagination(PaginationProps{Page: 1, Pages: 2, Path: "/x", PageParam: "p", AriaLabel: "Pages", Island: Island{Endpoint: "/\\evil.com/x", Signal: "apps"}}, nil)
	})
	mustPanic(t, "same-origin", func() {
		OptimisticAction(OptimisticActionProps{Endpoint: "/\\evil.com/x", IdleLabel: "Follow", SuccessLabel: "Following"}, nil)
	})
}

func TestSafeRefusesFoldedAndPrivilegedKeys(t *testing.T) {
	got := Badge(BadgeProps{Label: "x", ExtraAttrs: html.Attrs{
		"DATA-CUI-RPC": "/evil", "Data-Island": "smuggled", "data-behavior": "/evil.js", "data-action": "delete",
		"data-param-id": "1", "data-kiln-tool": "t", "STYLE": "display:none", "data-hui-reveal": "", "DATA-HUI-WHEN": "forged", "data-testid": "kept",
	}}, nil)
	hasNone(t, got, "/evil", "smuggled", "delete", "data-param", "data-kiln", "display:none", "data-hui-", "forged")
	hasAll(t, got, `data-testid="kept"`)
}

func TestAlertDismissIsAnIsland(t *testing.T) {
	hasAll(t, Alert(AlertProps{Title: "Deploy failed", DismissHref: "/apps?dismiss=1", Island: fixtureIsland}, nil),
		`href="/apps?dismiss=1"`, `data-cui-rpc="/island/apps?dismiss=1" data-cui-rpc-method="GET" data-cui-rpc-signal="apps"`)
	mustPanic(t, "Island", func() { Alert(AlertProps{Title: "Deploy failed", DismissHref: "/apps?dismiss=1"}, nil) })
}

func TestFormRefusesIslandAndRequestTogether(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		hasAll(t, r.(string), "Island", "Request", "pick one")
	}()
	Form(FormProps{Action: "/apps", Island: fixtureIsland, Request: Action{"data-cui-rpc": "/apps"}}, nil)
}

func TestFormAcceptsIslandOrRequestAlone(t *testing.T) {
	hasAll(t, Form(FormProps{Action: "/apps", Island: fixtureIsland}, nil), "data-cui-rpc")
	hasAll(t, Form(FormProps{Action: "/apps", Request: Action{"data-cui-rpc": "/apps"}}, nil), `data-cui-rpc="/apps"`)
}

func TestSweepFeedbackActionPartsCannotStealTheLifecycle(t *testing.T) {
	root := html.Attrs{"aria-busy": "true", "ARIA-PRESSED": "true", "aria-live": "assertive", "data-state": "committed", "data-testid": "keep"}
	got := OptimisticAction(OptimisticActionProps{Endpoint: "/save", IdleLabel: "Save", SuccessLabel: "Saved", Parts: Parts{Attrs: PartAttrs{PartRoot: root}}}, nil)
	hasNone(t, got, "aria-busy", "aria-pressed", "aria-live")
	hasAll(t, got, `data-state="idle"`, `data-testid="keep"`)
	if root["aria-busy"] != "true" || root["ARIA-PRESSED"] != "true" || len(root) != 5 {
		t.Errorf("caller root part attrs mutated: %v", root)
	}
}

func TestSweepFeedbackUntoggleEndpointImpliesUntoggle(t *testing.T) {
	base := ToggleActionProps{Endpoint: "/w", IdleLabel: "Watch", CommittedLabel: "Watching", Committed: true}
	withEp := base
	withEp.UntoggleEndpoint = "/unwatch"
	hasAll(t, ToggleAction(withEp, nil), `data-hui-action-untoggle="/unwatch"`)
	local := base
	local.AllowUntoggle = true
	hasAll(t, ToggleAction(local, nil), `data-hui-action-untoggle=""`)
	hasNone(t, ToggleAction(base, nil), "data-hui-action-untoggle")
}

func TestSweepFeedbackActionMethodOmitsPOST(t *testing.T) {
	for _, m := range []string{"", "POST"} {
		hasNone(t, OptimisticAction(OptimisticActionProps{Endpoint: "/f", Method: m, IdleLabel: "a", SuccessLabel: "b"}, nil), "data-hui-action-method")
	}
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		hasAll(t, ToggleAction(ToggleActionProps{Endpoint: "/f", Method: m, IdleLabel: "a", CommittedLabel: "b"}, nil), `data-hui-action-method="`+m+`"`)
	}
	mustPanic(t, "Method", func() {
		ToggleAction(ToggleActionProps{Endpoint: "/f", Method: "post", IdleLabel: "a", CommittedLabel: "b"}, nil)
	})
}

func TestSweepFeedbackButtonNeedsAName(t *testing.T) {
	mustPanic(t, "AriaLabel", func() { Button(ButtonProps{Icon: SpecimenGlyph}, nil) })
	hasAll(t, Button(ButtonProps{AriaLabel: "Close", Icon: SpecimenGlyph}, nil), `aria-label="Close"`)
}

func TestSweepFeedbackExternalOwnsTargetAndRel(t *testing.T) {
	got := Button(ButtonProps{Label: "Docs", Href: "https://example.com", External: true, ExtraAttrs: html.Attrs{"TARGET": "_self", "Rel": "opener"}}, nil)
	hasAll(t, got, `rel="noopener noreferrer"`, `target="_blank"`)
	hasNone(t, got, "_self", `"opener"`)
}

func TestSweepFeedbackPopoverTriggerStartsCollapsed(t *testing.T) {
	hasAll(t, Button(ButtonProps{Label: "Menu", PopoverTarget: "m", HasPopup: "menu"}, nil), `aria-expanded="false"`, `popovertarget="m"`)
	hasNone(t, Button(ButtonProps{Label: "Menu", PopoverTarget: "m"}, nil), "aria-expanded")
}

func TestSweepFeedbackToastTemplateRefusesBadNames(t *testing.T) {
	for _, v := range []string{"Neutral", "a b", "-x", "info", "danger"} {
		mustPanic(t, "Variants", func() { ToastTemplate(ToastTemplateProps{Variants: []string{v}}, nil) })
	}
	mustPanic(t, "StyleName", func() { ToastTemplate(ToastTemplateProps{StyleName: "ui notification"}, nil) })
	hasAll(t, ToastTemplate(ToastTemplateProps{Variants: []string{"neutral"}, StyleName: "ui-notification", Glyphs: map[string]string{"neutral": "*"}}, Classes{"root--neutral": "t--neutral"}),
		`data-cui-comp="ui-notification"`, "data-hui-toast-variants=", "t--neutral")
}

func TestSweepFeedbackAlertRequiresContent(t *testing.T) {
	mustPanic(t, "Title, Text or Body", func() { Alert(AlertProps{Tone: "danger", ToneWord: "Error"}, nil) })
	hasAll(t, Alert(AlertProps{Body: render.HTML("<ul><li>x</li></ul>")}, nil), "<li>x</li>")
}

const (
	copyControl = `<span data-hui-copy data-hui-copy-target="code" data-hui-copy-copied="Copied" data-hui-copy-back="Copy" ` +
		`data-hui-copy-sentence="Copied {{name}}" data-hui-copy-failed="Could not copy {{name}}" data-hui-copy-failed-label="Not copied" data-hui-copy-name="the command">` +
		`<button id="cp" type="button" data-hui-copy-label>Copy</button><span data-hui-copy-status></span></span>`
	copyWrapper = `<pre id="code">npm i gofastr</pre>` + copyControl
	plainCopy   = `<span data-hui-copy data-hui-copy-target="code" data-hui-copy-copied="Copied" data-hui-copy-back="Copy">` +
		`<button id="cp" type="button" data-hui-copy-label>Copy</button><span data-hui-copy-status></span></span>`
	copyToastWrapper = `<pre id="code">npm i gofastr</pre>` +
		`<span data-hui-copy data-hui-copy-target="code" data-hui-copy-copied="Copied" data-hui-copy-back="Copy" ` +
		`data-hui-copy-sentence="Copied {{name}}" data-hui-copy-failed="Could not copy {{name}}" data-hui-copy-name="the command">` +
		`<button id="cp" type="button" data-hui-copy-label data-hui-copy-toast='{"title":"Copied it","variant":"success"}'>Copy</button>` +
		`<span data-hui-copy-status></span></span>`
	insertToastSoon = `setTimeout(() => { const n = document.createElement('div'); n.textContent = 'a toast'; document.body.appendChild(n); }, 100);`
	raOrder         = `Array.from(document.querySelectorAll('[data-hui-sortable-item]')).map(function (li) { return li.getAttribute('data-hui-sort-key'); }).join(',')`
)

func copiedFrom(t *testing.T, field, edit string) string {
	t.Helper()
	ctx := openBehavior(t, field+plainCopy, CopyBehaviorName)
	mustEval(t, ctx, `window.__copied = null;
		Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: (t) => { window.__copied = t; return Promise.resolve(); }}});
		`+edit+`;
		document.getElementById('cp').click()`)
	time.Sleep(200 * time.Millisecond)
	return evalString(t, ctx, `JSON.stringify(window.__copied)`)
}

func TestCopySkipsRevealedPassword(t *testing.T) {
	ctx := openBehavior(t, string(Password(PasswordProps{Name: "credential", ID: "code"}, nil))+copyControl, CopyBehaviorName, BehaviorName)
	got := evalInto[struct {
		Type   string
		Writes int
	}](t, ctx, `(() => {
		let writes = 0;
		Object.defineProperty(navigator, 'clipboard', {value: {writeText: () => { writes++; return Promise.resolve(); }}});
		const input = document.getElementById('code'), copy = document.getElementById('cp');
		input.value = 'dummy';
		copy.click();
		document.querySelector('[data-hui-reveal]').click();
		copy.click();
		return {type: input.type, writes};
	})()`)
	if got.Type != "text" {
		t.Fatalf("reveal left input type %q, want text", got.Type)
	}
	if got.Writes != 0 {
		t.Fatalf("clipboard got %d writes across concealed and revealed states, want none", got.Writes)
	}
}

func TestE2E_CopySaysWhatTheClipboardAnswered(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, clipboard, want string }{
		{"refused", `{writeText: () => Promise.reject(new DOMException('denied', 'NotAllowedError'))}`, "Not copied|failed|Could not copy the command"},
		{"missing", `undefined`, "Not copied|failed|Could not copy the command"},
		{"resolved", `{writeText: () => Promise.resolve()}`, "Copied|done|Copied the command"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := openBehavior(t, copyWrapper, CopyBehaviorName)
			mustEval(t, ctx, `Object.defineProperty(navigator, 'clipboard', {configurable: true, value: `+c.clipboard+`}); document.getElementById('cp').click()`)
			time.Sleep(300 * time.Millisecond)
			got := evalString(t, ctx, `document.getElementById('cp').textContent + '|' + (document.querySelector('[data-hui-copy]').getAttribute('data-hui-copy-state') || 'none') + '|' + document.querySelector('[data-hui-copy-status]').textContent`)
			if got != c.want {
				t.Fatalf("[label|state|status] = %q, want %q", got, c.want)
			}
		})
	}
}

func TestE2E_CopyReadsAFieldsValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, field string }{
		{"input", `<input id="code" value="as rendered">`},
		{"textarea", `<textarea id="code">as rendered</textarea>`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := copiedFrom(t, c.field, `document.getElementById('code').value = 'as edited'`); got != `"as edited"` {
				t.Fatalf("copied %s, want the field's current value", got)
			}
		})
	}
}

func TestE2E_CopyToastCrossesTheModuleSplit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, body, row string }{
		{"with a stack", copyToastWrapper + string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications"}, nil)),
			`[data-hui-toast-stack] [data-hui-toast-id] [data-hui-toast-title]`},
		{"without a stack", copyToastWrapper, `[data-cui-toast-fallback] strong`},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := openBehavior(t, c.body, CopyBehaviorName)
			mustEval(t, ctx, `Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: () => Promise.resolve()}}); document.getElementById('cp').click()`)
			if !pollTrue(ctx, `(function(){var t=document.querySelector('`+c.row+`');return !!t && t.textContent==='Copied it';})()`) {
				t.Fatalf("no toast after a copy that toasts; body:\n%s", evalString(t, ctx, `document.body.innerHTML`))
			}
		})
	}
}

func TestE2E_CopyNeverReadsAPasswordField(t *testing.T) {
	t.Parallel()
	if got := copiedFrom(t, `<input id="code" type="password" value="hunter2">`, ``); got != "null" {
		t.Fatalf("a password field was copied: %s", got)
	}
}

func TestE2E_CopyKeepsAFieldsWhitespace(t *testing.T) {
	t.Parallel()
	if got := copiedFrom(t, `<textarea id="code"></textarea>`, `document.getElementById('code').value = '  indented\n'`); got != `"  indented\n"` {
		t.Fatalf("copied %s, want the field's value with its whitespace", got)
	}
}

func TestCopyPreservesPreformattedText(t *testing.T) {
	t.Parallel()
	const source = "  line 1\n  line 2\n"
	for _, tc := range []struct{ name, target, want string }{
		{"pre", `<pre id="code">` + source + `</pre>`, source},
		{"ordinary text", `<div id="code">` + source + `</div>`, "line 1 line 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openBehavior(t, tc.target+copyControl, CopyBehaviorName)
			got := evalString(t, ctx, `(() => {
				let copied = '';
				Object.defineProperty(navigator, 'clipboard', {value: {writeText: text => { copied = text; return Promise.resolve(); }}});
				document.getElementById('cp').click();
				return copied;
			})()`)
			if got != tc.want {
				t.Fatalf("clipboard got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestE2E_CopyFailureAfterSuccessRestoresTheLabel(t *testing.T) {
	t.Parallel()
	ctx := openBehavior(t, `<pre id="code">npm i gofastr</pre>`+plainCopy, CopyBehaviorName)
	mustEval(t, ctx, `
		Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: () => Promise.resolve()}});
		document.getElementById('cp').click();
		setTimeout(() => {
			Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: () => Promise.reject(new DOMException('denied', 'NotAllowedError'))}});
			document.getElementById('cp').click();
		}, 200)`)
	time.Sleep(4 * time.Second)
	if got := evalString(t, ctx, `document.getElementById('cp').textContent + '|' + (document.querySelector('[data-hui-copy]').getAttribute('data-hui-copy-state') || 'none')`); got != "Copy|none" {
		t.Fatalf("[label|state] = %q after a success then a failure, want Copy|none", got)
	}
}

func TestE2E_GalleryDeeplinkRoundTripsThroughDecodeURIComponent(t *testing.T) {
	const src, alt = "/img/p.jpg?w=1200&fmt=webp", "Tom & Jerry = friends + foes"
	raw := galleryDeeplink(t, GalleryItem{Src: src, Alt: alt})
	ctx := behaviorPage(t, startBehaviorServer(t, `<span id="dl">`+stdhtml.EscapeString(raw)+`</span>`))
	got := evalInto[map[string]string](t, ctx, `(() => {
		const out = {};
		for (const pair of document.getElementById('dl').textContent.split('&')) {
			const eq = pair.indexOf('=');
			if (eq < 0) continue;
			out[decodeURIComponent(pair.slice(0, eq))] = decodeURIComponent(pair.slice(eq + 1));
		}
		return out;
	})()`)
	if got["src"] != src || got["alt"] != alt {
		t.Fatalf("decodeURIComponent reads %v from %q; want src=%q alt=%q", got, raw, src, alt)
	}
}

func TestE2E_ThemeToggleSyncsSiblings(t *testing.T) {
	t.Parallel()
	group := func(id string) string {
		return `<div id="` + id + `" data-hui-theme-toggle="" role="radiogroup" aria-label="Colour scheme">` +
			`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="light">Light</button>` +
			`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="auto">Auto</button>` +
			`<button type="button" role="radio" aria-checked="false" data-hui-theme-option="dark">Dark</button></div>`
	}
	ctx := openBehavior(t, group("one")+group("two"), NavigationBehaviorName)
	mustClick(t, ctx, `#one [data-hui-theme-option="dark"]`)
	if !pollTrue(ctx, `[...document.querySelectorAll('[data-hui-theme-option="dark"]')].every(o => o.getAttribute('aria-checked') === 'true')`) {
		state := evalString(t, ctx, `[...document.querySelectorAll('[data-hui-theme-option]')].map(o => o.closest('[id]').id+':'+o.dataset.huiThemeOption+'='+o.getAttribute('aria-checked')).join(' ')`)
		t.Fatalf("the second toggle kept its old choice: %s", strings.TrimSpace(state))
	}
}

func TestE2E_FullscreenMovesLiveContentIntoDialogAndRestores(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	markup := string(Fullscreen(FullscreenProps{ID: "fs", Title: "Live workspace"}, nil, render.HTML(`<input id="fs-draft" value="hello">`)))
	ctx := openBehavior(t, markup, "headless-fullscreen")
	mustEval(t, ctx, `document.getElementById('fs-draft').value = 'edited-live'`)
	mustClick(t, ctx, `#fs [data-hui-fullscreen-trigger]`)
	mustPoll(t, ctx, `(() => {
		const d = document.querySelector('#fs [data-hui-fullscreen-dialog]'), inp = d && d.querySelector('#fs-draft');
		return !!d && d.open && !!inp && inp.value === 'edited-live' && document.querySelectorAll('#fs-draft').length === 1;
	})()`, "fullscreen dialog did not open with live moved content (zero duplicate IDs)")
	mustClick(t, ctx, `#fs [data-hui-fullscreen-close]`)
	mustPoll(t, ctx, `(() => {
		const d = document.querySelector('#fs [data-hui-fullscreen-dialog]'), slot = document.querySelector('#fs [data-hui-fullscreen-slot]'), inp = slot && slot.querySelector('#fs-draft');
		return !!d && !d.open && !!inp && inp.value === 'edited-live' && document.activeElement === document.querySelector('#fs [data-hui-fullscreen-trigger]');
	})()`, "closing fullscreen did not restore live node inline and return focus to trigger")
}

func TestE2E_FullscreenUsesSharedScrollLock(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	markup := string(Fullscreen(FullscreenProps{ID: "fs-lock", Title: "Scroll lock"}, nil, render.HTML(`<p>body</p>`)))
	ctx := openBehavior(t, markup, "headless-fullscreen")
	mustClick(t, ctx, `#fs-lock [data-hui-fullscreen-trigger]`)
	mustPoll(t, ctx, `document.documentElement.style.overflow === 'hidden'`, "opening fullscreen did not lock document scroll")
	mustEval(t, ctx, `window.__gofastr.doc.lockScroll('nested-overlay'); window.__gofastr.doc.unlockScroll('nested-overlay');`)
	mustPoll(t, ctx, `document.documentElement.style.overflow === 'hidden'`, "closing a nested overlay unlocked scroll while fullscreen was still open")
	mustEval(t, ctx, `window.__gofastr.doc.lockScroll('nested-overlay')`)
	mustClick(t, ctx, `#fs-lock [data-hui-fullscreen-close]`)
	mustPoll(t, ctx, `!document.querySelector('#fs-lock [data-hui-fullscreen-dialog]').open && document.documentElement.style.overflow === 'hidden'`, "closing fullscreen cleared a still-held nested scroll lock")
	mustEval(t, ctx, `window.__gofastr.doc.unlockScroll('nested-overlay')`)
	mustPoll(t, ctx, `document.documentElement.style.overflow === ''`, "scroll stayed locked after both fullscreen and nested overlay unlocked")
}

func TestE2E_PaneHostLifecycleAndFocus(t *testing.T) {
	t.Parallel()
	page := string(PaneHost(PaneHostProps{
		Primary:   render.Text("The list"),
		Secondary: render.HTML(`<a id="in-pane" href="/x">detail</a>`),
	}, nil)) + `<button type="button" id="open-btn" data-hui-pane-open-control="secondary">Open</button><button type="button" id="close-btn" data-hui-pane-close="secondary">Close</button>`
	ctx := openBehavior(t, page, "headless-panehost")
	mustEval(t, ctx, `document.getElementById('open-btn').click()`)
	mustPoll(t, ctx, `!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden') && document.activeElement === document.getElementById('in-pane')`,
		"opening the pane did not reveal it and hand focus to its first tabbable")
	mustEval(t, ctx, `document.getElementById('in-pane').focus(); document.getElementById('close-btn').click()`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`, "closing the pane did not hide it")
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('open-btn').click()`),
		chromedp.Sleep(100*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown',{key:'Escape',bubbles:true,cancelable:true}))`),
		chromedp.Sleep(100*time.Millisecond),
	)
	mustPoll(t, ctx, `!document.querySelector('[data-hui-pane="secondary"]').hasAttribute('hidden')`,
		"Escape closed an inline column at desktop width: Escape is light-dismiss for the overlay drawer only")
}

func TestE2E_SidebarStorageContract(t *testing.T) {
	t.Parallel()
	keyed := Sidebar(SidebarProps{NavLabel: "Primary", Variant: "collapsible", Collapse: "auto", CollapseStorageKey: "nav.side", Items: []SidebarItem{{Label: "One", Href: "/one"}}}, nil)
	keyless := Sidebar(SidebarProps{NavLabel: "Other", Variant: "collapsible", Items: []SidebarItem{{Label: "Two", Href: "/two"}}}, nil)
	ctx := openBehavior(t, string(keyed)+string(keyless), "headless-sidebar")
	mustEval(t, ctx, `document.querySelector('[data-hui-sidebar-storage] [data-hui-sidebar-toggle]').click()`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-sidebar-storage]').getAttribute('data-collapsed') === 'true' &&
		document.querySelector('[data-hui-sidebar-storage] [data-hui-sidebar-toggle]').getAttribute('aria-expanded') === 'false' &&
		localStorage.getItem('gofastr.sidebar-collapse.' + encodeURIComponent('nav.side')) === 'true'`,
		"the keyed sidebar did not persist its collapse under the namespaced key")
	mustEval(t, ctx, `Array.from(document.querySelectorAll('[data-hui-sidebar]')).find(r => !r.hasAttribute('data-hui-sidebar-storage')).querySelector('[data-hui-sidebar-toggle]').click()`)
	mustPoll(t, ctx, `Array.from(document.querySelectorAll('[data-hui-sidebar]')).find(r => !r.hasAttribute('data-hui-sidebar-storage')).getAttribute('data-collapsed') === 'true' &&
		Object.keys(localStorage).filter(k => k.indexOf('gofastr.sidebar-collapse.') === 0).length === 1`,
		"the keyless sidebar wrote storage, or the keyed one lost its single entry")
}

func TestSidebarMissingLabelUsesNav(t *testing.T) {
	t.Parallel()
	for _, expandOnly := range []bool{false, true} {
		p := SidebarProps{NavLabel: "Navigation", Variant: "collapsible", Items: []SidebarItem{{Label: "Start", Href: "/start"}}}
		wantExpanded, wantCollapsed := "Fold menu", "Navigation"
		p.CollapseLabel = wantExpanded
		if expandOnly {
			p.CollapseLabel, p.ExpandLabel = "", "Unfold menu"
			wantExpanded, wantCollapsed = "Navigation", "Unfold menu"
		}
		ctx := openBehavior(t, string(Sidebar(p, nil)), "headless-sidebar")
		for _, want := range []string{wantCollapsed, wantExpanded, wantCollapsed} {
			mustEval(t, ctx, `document.querySelector('[data-hui-sidebar-toggle]').click()`)
			if label := evalString(t, ctx, `document.querySelector('[data-hui-sidebar-toggle]').getAttribute('aria-label')`); label != want {
				t.Errorf("expandOnly=%v: label %q, want %q", expandOnly, label, want)
			}
		}
	}
}

func raLogin(mux *http.ServeMux) {
	mux.HandleFunc("/login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Sign in</title></head><body><main role="main"><h1 id="login">Sign in</h1></main></body></html>`)
	})
}

func TestE2E_SortableRedirectedCommitNotSaved(t *testing.T) {
	t.Parallel()
	_, ctx := openBehaviorMux(t, sortablePage(SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"}), func(mux *http.ServeMux) {
		raLogin(mux)
		mux.HandleFunc("/commit", func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		})
	}, "headless-sortablelist")
	chromedptest.MustDo(t, ctx, kbReorder("a"))
	if !pollTrue(ctx, raOrder+` === 'a,b'`) {
		t.Fatalf("a redirected commit must revert the rows; order is %q", evalString(t, ctx, raOrder))
	}
	var live string
	if !waitLive(ctx, "Save failed. Reverted.") {
		readLive(ctx, &live)
		t.Errorf("the live region says %q, want the reverted copy", live)
	}
}

func TestE2E_SortableRedirectedConflictRefreshMountsNothing(t *testing.T) {
	t.Parallel()
	var stolen atomic.Int32
	_, ctx := openBehaviorMux(t, sortableConflictPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.WriteHeader(http.StatusConflict)
		})
		mux.HandleFunc("/conflict", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/conflict2", http.StatusSeeOther)
		})
		mux.HandleFunc("/conflict2", func(w http.ResponseWriter, _ *http.Request) {
			stolen.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, string(SortableItems(SortableListProps{Label: "Column B", Items: []SortableItem{{Key: "k9", Label: "STOLEN"}}}, nil)))
		})
	}, "headless-sortablelist")
	chromedptest.MustDo(t, ctx, kbCrossMove("k1"))
	for deadline := time.Now().Add(5 * time.Second); stolen.Load() == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
	}
	if stolen.Load() == 0 {
		t.Fatal("the conflict refresh never followed the redirect")
	}
	if !pollTrue(ctx, `!!document.querySelector('[data-hui-sortable-container="a"] > [data-hui-sort-key="k1"]')`) {
		t.Error("the move must roll back to column A")
	}
	if evalBool(t, ctx, `!!document.querySelector('[data-hui-sort-key="k9"]')`) {
		t.Error("the redirect target's rows replaced the column")
	}
}

func TestE2E_SelectionCopyRedirectedFails(t *testing.T) {
	t.Parallel()
	body := `<div data-hui-selection><label><input type="checkbox" name="ids" value="r2" checked> two</label>` +
		`<span data-hui-selection-copy="/export.csv" data-hui-selection-copied="Copied {{n}} rows" ` +
		`data-hui-selection-copy-failed="The rows could not be copied."><button id="copy" type="button">Copy</button></span></div>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		raLogin(mux)
		mux.HandleFunc("/export.csv", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		})
	}, "headless-selection-copy")
	mustEval(t, ctx, `(() => {
		window.__clip = ''; window.__toasts = [];
		Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {
			write: (items) => items[0].getType('text/plain').then((b) => b.text()).then((t) => { window.__clip = t; }),
			writeText: (t) => { window.__clip = t; return Promise.resolve(); },
		}});
		window.__gofastr.toast = (cfg) => { window.__toasts.push(cfg); return 't'; };
		document.getElementById('copy').click();
	})()`)
	mustPoll(t, ctx, `window.__toasts.length > 0`, "no toast arrived")
	if clip := evalString(t, ctx, `window.__clip`); clip != "" {
		t.Errorf("the clipboard holds %d bytes of the redirect target", len(clip))
	}
	if toast := evalString(t, ctx, `window.__toasts[0].title`); toast != "The rows could not be copied." {
		t.Errorf("toast %q, want the copy-failed words", toast)
	}
}

func TestE2E_WizardFocusSurvivesAnUnrelatedInsertion(t *testing.T) {
	t.Parallel()
	answer := wizardIslandPage(t, 1, "")
	_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(600 * time.Millisecond)
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(answer))
		})
	}, WizardBehaviorName, "rpc")
	mustEval(t, ctx, `document.querySelector('[data-hui-step-wizard-action="next"]').click();`+insertToastSoon)
	mustPoll(t, ctx, `document.querySelector('[data-hui-step-wizard-current="1"]') !== null`, "the step answer never landed")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.activeElement ? document.activeElement.tagName + ':' + document.activeElement.textContent : ''`); got != "H2:Build" {
		t.Fatalf("after the step answer focus is on %q, want the new step's heading H2:Build", got)
	}
}

func TestE2E_RepeaterFocusSurvivesAnUnrelatedInsertion(t *testing.T) {
	t.Parallel()
	region := func(rows int, status string) string {
		items := make([]RepeaterItem, rows)
		for i := range items {
			items[i] = RepeaterItem{Fields: []render.HTML{render.Text("")}}
		}
		return `<div data-cui-signal="guests" data-cui-signal-mode="html">` + string(Repeater(RepeaterProps{
			Name: "guests", Label: "Guests", Items: items, Action: "/__hui/guests",
			Island: Island{Endpoint: "/__hui/guests", Signal: "guests"}, Status: status,
		}, nil)) + `</div>`
	}
	_, ctx := openBehaviorMux(t, region(1, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/guests", func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(600 * time.Millisecond)
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(region(2, "Added a row.")))
		})
	}, CollectionsBehaviorName, "rpc")
	mustEval(t, ctx, `document.querySelector('[data-hui-repeater-action="add"]').click();`+insertToastSoon)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-repeater-item]').length === 2`, "the island answer never landed")
	time.Sleep(300 * time.Millisecond)
	if got := evalString(t, ctx, `document.activeElement && document.activeElement.getAttribute('data-hui-repeater-action') || document.activeElement.tagName`); got != "add" {
		t.Fatalf("after the add answer focus is on %q, want the add control", got)
	}
}

const (
	carouselLayout = `<style>[data-hui-carousel-track]{display:flex;width:600px;overflow-x:auto;scroll-snap-type:x mandatory}[data-hui-carousel-track]>*{flex:0 0 var(--w,600px);scroll-snap-align:start}</style>`
	dotsState      = `(id) => { const dots = [...document.querySelectorAll('#' + id + ' [data-hui-carousel-goto]')]; return {shown: dots.filter(d => !d.hidden).length, current: dots.findIndex(d => d.getAttribute('aria-current') === 'true')}; }`
)

func carouselHTML(id string, n int, loop bool) render.HTML {
	slides := make([]CarouselSlide, n)
	for i := range slides {
		slides[i] = CarouselSlide{Content: render.Text("Slide " + string(rune('1'+i)))}
	}
	return Carousel(CarouselProps{Label: "Demo", ID: id, Loop: loop, Slides: slides}, nil)
}

func rotatingCarousel(id string, ms int, n int, loop bool) string {
	slides := make([]CarouselSlide, n)
	for i := range slides {
		slides[i] = CarouselSlide{Content: render.Text("Slide " + string(rune('a'+i)))}
	}
	return string(Carousel(CarouselProps{Label: "Rotating", ID: id, AutoRotateMS: ms, Loop: loop, Slides: slides}, nil))
}

func currentSlideJS(id string) string {
	return `(() => { const s = document.querySelectorAll('#` + id + ` [data-hui-carousel-track] > [aria-label]'); for (let i = 0; i < s.length; i++) if (s[i].getAttribute('aria-current') === 'true') return i; return -1; })()`
}

func carouselCurrent(t *testing.T, ctx context.Context, id string) int {
	t.Helper()
	return evalInt(t, ctx, currentSlideJS(id))
}

func countCarouselStepsJS(id string) string {
	return `(() => { if (window.__stepObs) window.__stepObs.disconnect(); window.__steps = 0; window.__stepObs = new MutationObserver((ms) => { for (const m of ms) if (m.target.getAttribute('aria-current') === 'true') window.__steps++; }); window.__stepObs.observe(document.querySelector('#` + id + ` [data-hui-carousel-track]'), { attributes: true, subtree: true, attributeFilter: ['aria-current'] }); })();`
}

func emulateReducedMotion() chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
		Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}},
	})
}

// --- Carousel Core, Keyboard, Rotation, Pause ---

func TestE2E_CarouselControlsAndStatus(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("ctl", 3, false)), CarouselBehaviorName)
	if got := carouselCurrent(t, ctx, "ctl"); got != 0 {
		t.Fatalf("initial = %d", got)
	}
	mustClick(t, ctx, `#ctl [data-hui-carousel-next]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 1`, "Next did not step to slide 1")
	if got := evalString(t, ctx, `document.querySelector('#ctl [data-hui-carousel-track]').getAttribute('data-hui-carousel-status')`); got != "Slide 2 of 3" {
		t.Fatalf("status = %q", got)
	}
	mustPoll(t, ctx, `document.querySelector('#ctl [data-hui-carousel-goto="1"]').getAttribute('aria-current') === 'true'`, "dot 1 not current")
	mustClick(t, ctx, `#ctl [data-hui-carousel-goto="2"]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 2`, "dot 2 did not jump")
	mustClick(t, ctx, `#ctl [data-hui-carousel-next]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 2`, "Next stepped past end without loop")
	mustClick(t, ctx, `#ctl [data-hui-carousel-prev]`)
	mustPoll(t, ctx, currentSlideJS("ctl")+` === 1`, "Prev did not step back")
}

func TestE2E_CarouselLoopsAtTheEnds(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("loop", 2, true)), CarouselBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#loop [data-hui-carousel-next]`)), chromedp.Click(chromedp.CSS(`#loop [data-hui-carousel-next]`)))
	mustPoll(t, ctx, currentSlideJS("loop")+` === 0`, "Next did not wrap under Loop")
}

func TestE2E_CarouselKeyboardAndRTL(t *testing.T) {
	ctx := openBehavior(t, `<div dir="rtl">`+string(carouselHTML("kb", 3, false))+`</div>`, CarouselBehaviorName)
	key := func(k string) {
		mustEval(t, ctx, `document.querySelector('#kb [data-hui-carousel-track]').focus()`)
		dispatchKey(t, ctx, "", k)
	}
	key("ArrowLeft")
	mustPoll(t, ctx, currentSlideJS("kb")+` === 1`, "RTL ArrowLeft did not step forward")
	key("End")
	if carouselCurrent(t, ctx, "kb") != 2 {
		t.Fatal("End did not jump to last slide")
	}
	key("Home")
	if carouselCurrent(t, ctx, "kb") != 0 {
		t.Fatal("Home did not jump to first slide")
	}
}

func TestE2E_CarouselInsertedAfterLoadIsArmed(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("first", 2, false)), CarouselBehaviorName)
	mustEval(t, ctx, `(() => { const d = document.createElement('div'); d.innerHTML = `+"`"+string(carouselHTML("late", 2, false))+"`"+`; document.body.appendChild(d.firstElementChild); })()`)
	mustClick(t, ctx, `#late [data-hui-carousel-next]`)
	mustPoll(t, ctx, currentSlideJS("late")+` === 1`, "inserted carousel not armed")
}

func TestE2E_CarouselDetachClearsItsTimer(t *testing.T) {
	ctx := openBehavior(t, rotatingCarousel("rot-gone", 300, 2, false)+rotatingCarousel("rot-stays", 300, 2, false), CarouselBehaviorName)
	mustPoll(t, ctx, currentSlideJS("rot-gone")+` === 1`, "300ms carousel never advanced")
	mustEval(t, ctx, `(() => { window.__clearSpy = []; const orig = window.clearInterval; window.clearInterval = function (id) { window.__clearSpy.push(id); return orig.call(window, id); }; document.getElementById('rot-gone').remove(); })()`)
	mustPoll(t, ctx, `window.__clearSpy.length >= 1`, "detach cleared no interval")
	mustEval(t, ctx, `document.querySelector('#rot-stays [data-hui-carousel-goto="0"]').click()`)
	mustPoll(t, ctx, currentSlideJS("rot-stays")+` === 1`, "surviving carousel stopped rotating")
}

func TestE2E_CarouselRotationAdvancesAndPauses(t *testing.T) {
	ctx := openBehavior(t, rotatingCarousel("rot-fast", 300, 2, false)+rotatingCarousel("rot-slow", 4000, 2, false), CarouselBehaviorName)
	mustPoll(t, ctx, currentSlideJS("rot-fast")+` === 1`, "300ms carousel never advanced")
	if carouselCurrent(t, ctx, "rot-slow") == 1 {
		t.Fatal("4000ms carousel stepped on 300ms timer")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#rot-fast [data-hui-carousel-goto="0"]').click(); document.querySelector('#rot-fast [data-hui-carousel-track]').focus();`+countCarouselStepsJS("rot-fast")),
		chromedp.Sleep(1100*time.Millisecond),
	)
	if n := evalInt(t, ctx, `window.__steps`); n != 0 {
		t.Fatalf("stepped %d times while focused", n)
	}
	chromedptest.MustDo(t, ctx, emulateReducedMotion(), chromedp.Evaluate[chromedp.Void](`document.activeElement.blur();`+countCarouselStepsJS("rot-fast")), chromedp.Sleep(1100*time.Millisecond))
	if n := evalInt(t, ctx, `window.__steps`); n != 0 {
		t.Fatalf("stepped %d times under reduced motion", n)
	}
}

func TestCarouselUsesLocalizedTotal(t *testing.T) {
	locale := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	words := (&Strings{CarouselSlide: "الشريحة {{n}} من {{total}}"}).ForRequest(locale)
	carousel := Carousel(CarouselProps{ID: "slides", Label: "Slides", Strings: words,
		Slides: []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}, {Content: render.Text("Three")}}}, nil)
	hasAll(t, carousel, "الشريحة ١ من ٣")
	ctx := openBehavior(t, string(carousel), CarouselBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'ar-EG'`), chromedp.Click(chromedp.CSS(`#slides [data-hui-carousel-next]`)))
	const want = "الشريحة ٢ من ٣"
	for _, expr := range []string{`document.querySelector('#slides [data-hui-carousel-live]').textContent`, `document.querySelector('#slides [data-hui-carousel-status]').getAttribute('data-hui-carousel-status')`} {
		if got := evalString(t, ctx, expr); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestE2E_CarouselArrowsInAFieldInsideASlide(t *testing.T) {
	c := Carousel(CarouselProps{Label: "Promos", ID: "pc", Slides: []CarouselSlide{
		{Content: render.HTML(`<input id="ci" type="text" value="abc">`)}, {Content: render.Text("two")}, {Content: render.Text("three")},
	}}, nil)
	ctx := openBehavior(t, string(c), CarouselBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`ci`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('ci').setSelectionRange(1,1)`), chromedp.KeyEvent(kb.ArrowRight), chromedp.KeyEvent(kb.End))
	time.Sleep(200 * time.Millisecond)
	if got := evalString(t, ctx, `JSON.stringify([document.getElementById('ci').selectionStart, `+currentSlideJS("pc")+`])`); got != `[3,0]` {
		t.Fatalf("caret/slide = %s, want [3,0]", got)
	}
	mustEval(t, ctx, `(() => { const tr = document.querySelector('#pc [data-hui-carousel-track]'); tr.setAttribute('tabindex', '-1'); tr.focus(); tr.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowRight', shiftKey: true, bubbles: true, cancelable: true})); })()`)
	time.Sleep(200 * time.Millisecond)
	if carouselCurrent(t, ctx, "pc") != 0 {
		t.Fatal("Shift+ArrowRight moved carousel")
	}
	dispatchKey(t, ctx, `#pc [data-hui-carousel-track]`, "ArrowRight")
	mustPoll(t, ctx, currentSlideJS("pc")+` === 1`, "plain ArrowRight did not step")
}

func TestE2E_CarouselInKeptChromeKeepsRotating(t *testing.T) {
	c := rotatingCarousel("rc", 250, 3, true)
	b := startBehaviorServer(t, "", func(mux *http.ServeMux) {
		mux.HandleFunc("/p1", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, c, keptRoutes+`<a id="go" href="/p2">next</a>`)
		})
		mux.HandleFunc("/p2", func(w http.ResponseWriter, r *http.Request) {
			chromeShellPage(w, c, keptRoutes+`<p id="arrived">p2</p>`)
		})
	})
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(b.srv.URL+"/p1"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(CarouselBehaviorName), "carousel never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__stay = 1; window.__rc = document.getElementById('rc')`), chromedp.Click(chromedp.ID(`go`)))
	mustPoll(t, ctx, `!!document.getElementById('arrived') && window.__stay === 1 && document.getElementById('rc') === window.__rc`, "chrome carousel not kept across nav")
	first := evalInt(t, ctx, `document.activeElement && document.activeElement.blur && document.activeElement.blur(); `+currentSlideJS("rc"))
	mustPoll(t, ctx, currentSlideJS("rc")+` !== `+fmt.Sprint(first), "kept chrome carousel stopped rotating")
}

func TestE2E_CarouselSaysTheSlideThroughTheLiveRegion(t *testing.T) {
	slides := []CarouselSlide{{Content: render.Text("One")}, {Content: render.Text("Two")}, {Content: render.Text("Three")}}
	body := string(Carousel(CarouselProps{Label: "Steps", ID: "cs", Slides: slides}, nil)) +
		string(Carousel(CarouselProps{Label: "Auto", ID: "ca", Slides: slides, AutoRotateMS: 300, Loop: true}, nil)) + `<button id="away">away</button>`
	ctx := openBehavior(t, body, CarouselBehaviorName)
	mustClick(t, ctx, `#cs [data-hui-carousel-next]`)
	mustPoll(t, ctx, `(() => { const l = document.querySelector('#cs [data-hui-carousel-live]'); return l.textContent === 'Slide 2 of 3' && l.getAttribute('aria-live') === 'polite'; })()`, "Next did not announce politely")
	mustFocus(t, ctx, `#away`)
	mustPoll(t, ctx, `(() => { const l = document.querySelector('#ca [data-hui-carousel-live]'); return l.textContent !== 'Slide 1 of 3' && l.getAttribute('aria-live') === 'off'; })()`, "auto step not quiet")
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`#ca [data-hui-carousel-next]`)), chromedp.Evaluate[chromedp.Void](`document.querySelector('#ca [data-hui-carousel-next]').click()`))
	mustPoll(t, ctx, `document.querySelector('#ca [data-hui-carousel-live]').getAttribute('aria-live') === 'polite'`, "user step on rotating carousel was quiet")
}

func TestE2E_CarouselPauseButtonHolds(t *testing.T) {
	ctx := openBehavior(t, rotatingCarousel("pz", 200, 3, true), CarouselBehaviorName)
	pressed := `document.querySelector('#pz [data-hui-carousel-pause]').getAttribute('aria-pressed')`
	if got := evalString(t, ctx, pressed); got != "false" {
		t.Fatalf("initial aria-pressed=%q", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('#pz [data-hui-carousel-pause]').click(); document.activeElement.blur();`+countCarouselStepsJS("pz")), chromedp.Sleep(900*time.Millisecond))
	if evalString(t, ctx, pressed) != "true" || evalInt(t, ctx, `window.__steps`) != 0 || evalString(t, ctx, `document.querySelector('#pz [data-hui-carousel-live]').getAttribute('aria-live')`) != "polite" {
		t.Fatal("Pause did not hold rotation or set polite live")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](countCarouselStepsJS("pz")), chromedp.Click(chromedp.CSS(`#pz [data-hui-carousel-pause]`)))
	if evalString(t, ctx, pressed) != "false" {
		t.Fatal("Play did not clear aria-pressed")
	}
	mustPoll(t, ctx, `window.__steps > 0`, "Play did not restart rotation")
}

func TestE2E_CarouselReducedMotionStartsHeld(t *testing.T) {
	b := startBehaviorServer(t, rotatingCarousel("rm", 200, 3, true))
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, emulateReducedMotion(), chromedp.Navigate(b.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPoll(t, ctx, modLoadedExpr(CarouselBehaviorName), "carousel never loaded")
	mustPoll(t, ctx, `document.querySelector('#rm [data-hui-carousel-pause]').getAttribute('aria-pressed') === 'true'`, "reduced motion did not start held")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](countCarouselStepsJS("rm")), chromedp.Sleep(700*time.Millisecond))
	if evalInt(t, ctx, `window.__steps`) != 0 {
		t.Fatal("stepped under reduced motion")
	}
	mustEval(t, ctx, `document.querySelector('#rm [data-hui-carousel-pause]').click(); document.activeElement.blur();`)
	mustPoll(t, ctx, `window.__steps > 0`, "Play under reduced motion did not start rotation")
}

func TestE2E_CarouselArrowsDisableAtTheEnds(t *testing.T) {
	ctx := openBehavior(t, string(carouselHTML("ends", 3, false)), CarouselBehaviorName)
	state := `JSON.stringify(['prev', 'next'].map(k => document.querySelector('#ends [data-hui-carousel-' + k + ']').getAttribute('aria-disabled')))`
	if got := evalString(t, ctx, state); got != `["true",null]` {
		t.Fatalf("start aria-disabled = %s", got)
	}
	mustClick(t, ctx, `#ends [data-hui-carousel-goto="2"]`)
	mustPoll(t, ctx, state+` === '[null,"true"]'`, "end aria-disabled wrong")
}

func TestE2E_CarouselEndsFollowTheLayout(t *testing.T) {
	style := `<style id="w">[data-hui-carousel-track]{display:flex;overflow-x:auto;inline-size:900px}[data-hui-carousel-track]>*{flex:0 0 300px}</style>`
	ctx := openBehavior(t, style+string(carouselHTML("lay", 3, false)), CarouselBehaviorName)
	next := `document.querySelector('#lay [data-hui-carousel-next]').getAttribute('aria-disabled')`
	mustPoll(t, ctx, next+` === 'true'`, "all in view did not disable Next")
	mustEval(t, ctx, `document.getElementById('w').textContent = document.getElementById('w').textContent.replace('flex:0 0 300px', 'flex:0 0 900px')`)
	mustPoll(t, ctx, next+` === null`, "one in view did not enable Next")
	mustEval(t, ctx, `document.getElementById('w').textContent = document.getElementById('w').textContent.replace('flex:0 0 900px', 'flex:0 0 300px')`)
	mustPoll(t, ctx, next+` === 'true'`, "back to all in view did not disable Next")
}

// --- Carousel Scroll, Multi-Slide Positions, RTL, Scale, Nesting ---

func TestE2E_CarouselScrollMovesTheDots(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+string(carouselHTML("swipe", 5, false)), CarouselBehaviorName)
	mustEval(t, ctx, `document.querySelector('#swipe [data-hui-carousel-track]').scrollLeft = 1200`)
	mustPoll(t, ctx, `(`+dotsState+`)('swipe').current === 2`, "scroll did not move dot to 2")
	if carouselCurrent(t, ctx, "swipe") != 2 {
		t.Error("aria-current slide != 2")
	}
}

func TestE2E_CarouselDotsCountPositions(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div id="wrap" style="--w:200px">`+string(carouselHTML("pos", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('pos').shown === 4`, "3-in-view of 6 should show 4 dots")
	for range 5 {
		mustClick(t, ctx, `#pos [data-hui-carousel-next]`)
	}
	mustPoll(t, ctx, `(`+dotsState+`)('pos').current === 3`, "Next did not stop at dot 3")
	mustEval(t, ctx, `document.getElementById('wrap').style.setProperty('--w', '600px')`)
	mustPoll(t, ctx, `(`+dotsState+`)('pos').shown === 6`, "wider slide did not restore 6 dots")
}

func TestE2E_CarouselNextStopsAtLast(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+string(carouselHTML("last", 6, false))+`</div>`, CarouselBehaviorName)
	for i := 1; i <= 3; i++ {
		mustClick(t, ctx, `#last [data-hui-carousel-next]`)
		mustPollf(t, ctx, fmt.Sprintf(`(%s)('last').current === %d`, dotsState, i), "Next %d failed", i)
	}
	mustPoll(t, ctx, `(() => { const tr = document.querySelector('#last [data-hui-carousel-track]'); return tr.scrollLeft >= tr.scrollWidth - tr.clientWidth - 1; })()`, "track did not settle at end")
	time.Sleep(400 * time.Millisecond)
	mustClick(t, ctx, `#last [data-hui-carousel-next]`)
	time.Sleep(time.Second)
	s := evalInto[map[string]float64](t, ctx, `(`+dotsState+`)('last')`)
	if s["current"] != 3 || s["shown"] != 4 {
		t.Errorf("at last position: %v", s)
	}
}

func TestE2E_CarouselRotationWraps(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+rotatingCarousel("rot", 300, 6, false)+`</div>`, CarouselBehaviorName)
	mustEval(t, ctx, `window.__seen = []; setInterval(() => window.__seen.push((`+dotsState+`)('rot').current), 50)`)
	mustPoll(t, ctx, `window.__seen.includes(3) && window.__seen.lastIndexOf(0) > window.__seen.indexOf(3)`, "rotation never wrapped 3 -> 0")
	if evalBool(t, ctx, `window.__seen.some(c => c > 3)`) {
		t.Error("rotation marked position past 3")
	}
}

func TestE2E_CarouselPeekReachesLastSlide(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:240px">`+string(carouselHTML("peek", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('peek').shown === 5`, "2.5-in-view should show 5 dots")
	for range 5 {
		mustClick(t, ctx, `#peek [data-hui-carousel-next]`)
	}
	mustPoll(t, ctx, `(() => { const tr = document.querySelector('#peek [data-hui-carousel-track]'); return tr.lastElementChild.getBoundingClientRect().right <= tr.getBoundingClientRect().right + 1; })()`, "last slide still clipped")
}

func TestE2E_CarouselRotationKeepsPage(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="block-size:3000px"></div>`+rotatingCarousel("fold", 300, 3, false), CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('fold').current === 2`, "rotation never reached slide 2")
	if evalInt(t, ctx, `Math.round(window.scrollY)`) != 0 {
		t.Error("rotation below fold scrolled page")
	}
}

func TestE2E_CarouselLoopWrapsPositions(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+string(carouselHTML("lw", 6, true))+`</div>`, CarouselBehaviorName)
	for i := 1; i <= 3; i++ {
		mustClick(t, ctx, `#lw [data-hui-carousel-next]`)
		mustPollf(t, ctx, fmt.Sprintf(`(%s)('lw').current === %d`, dotsState, i), "Next %d failed", i)
	}
	mustClick(t, ctx, `#lw [data-hui-carousel-next]`)
	mustPoll(t, ctx, `(`+dotsState+`)('lw').current === 0`, "Loop did not wrap from last position")
}

func TestE2E_CarouselEndKeyStopsAtLast(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px">`+string(carouselHTML("end", 6, false))+`</div>`, CarouselBehaviorName)
	mustEval(t, ctx, `window.__marked = []; new MutationObserver(ms => ms.forEach(m => m.target.getAttribute('aria-current') === 'true' && window.__marked.push([...m.target.parentNode.children].indexOf(m.target)))).observe(document.querySelector('#end [data-hui-carousel-track]'), {subtree: true, attributeFilter: ['aria-current']}); document.querySelector('#end [data-hui-carousel-track]').focus();`)
	dispatchKey(t, ctx, "", "End")
	mustPoll(t, ctx, `(`+dotsState+`)('end').current === 3`, "End did not stop at position 3")
	if carouselCurrent(t, ctx, "end") != 3 {
		t.Fatal("End slide current != 3")
	}
	if marked := evalInto[[]int](t, ctx, `window.__marked`); slices.ContainsFunc(marked, func(i int) bool { return i > 3 }) {
		t.Errorf("End marked slide > 3: %v", marked)
	}
}

func TestE2E_CarouselCountsSlideGaps(t *testing.T) {
	layout := `<style>[data-hui-carousel-track]{display:flex;gap:20px;width:600px;overflow-x:auto;scroll-snap-type:x mandatory}[data-hui-carousel-track]>*{flex:0 0 190px;scroll-snap-align:start}</style>`
	ctx := openBehavior(t, layout+string(carouselHTML("gap", 6, false)), CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('gap').shown === 5`, "gap math did not yield 5 dots")
}

func TestE2E_CarouselScrollEndMarksLast(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:220px">`+string(carouselHTML("tail", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('tail').shown === 5`, "expected 5 positions")
	mustEval(t, ctx, `(() => { const tr = document.querySelector('#tail [data-hui-carousel-track]'); tr.scrollLeft = tr.scrollWidth; })()`)
	mustPoll(t, ctx, `(`+dotsState+`)('tail').current === 4`, "scroll end did not mark last position 4")
}

func TestE2E_CarouselRTLScrollMovesDots(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div dir="rtl" style="--w:200px">`+string(carouselHTML("rtl", 6, false))+`</div>`, CarouselBehaviorName)
	mustEval(t, ctx, `document.querySelector('#rtl [data-hui-carousel-track]').scrollLeft = -400`)
	mustPoll(t, ctx, `(`+dotsState+`)('rtl').current === 2`, "RTL scroll did not move dot to 2")
}

func TestE2E_CarouselResizeKeepsADotLit(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div id="rw">`+string(carouselHTML("rs", 6, false))+`</div>`, CarouselBehaviorName)
	mustClick(t, ctx, `#rs [data-hui-carousel-goto="5"]`)
	mustPoll(t, ctx, `(`+dotsState+`)('rs').current === 5`, "dot 5 did not activate")
	mustEval(t, ctx, `document.getElementById('rw').style.setProperty('--w', '200px')`)
	mustPoll(t, ctx, `(`+dotsState+`)('rs').shown === 4 && (`+dotsState+`)('rs').current === 3`, "resize did not clamp active dot to 3 of 4")
}

func TestE2E_CarouselRTLNextScrollsTrack(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div dir="rtl" style="--w:200px">`+string(carouselHTML("rtln", 6, false))+`</div>`, CarouselBehaviorName)
	mustClick(t, ctx, `#rtln [data-hui-carousel-next]`)
	mustClick(t, ctx, `#rtln [data-hui-carousel-next]`)
	mustPoll(t, ctx, `document.querySelector('#rtln [data-hui-carousel-track]').scrollLeft <= -399`, "RTL Next did not scroll track")
}

func TestE2E_CarouselScaledCountsPositions(t *testing.T) {
	ctx := openBehavior(t, carouselLayout+`<div style="--w:200px;transform:scale(.5);transform-origin:0 0">`+string(carouselHTML("half", 6, false))+`</div>`, CarouselBehaviorName)
	mustPoll(t, ctx, `(`+dotsState+`)('half').shown === 4`, "half scale did not count 4 dots")
	for range 3 {
		mustEval(t, ctx, `document.querySelector('#half [data-hui-carousel-next]').click()`)
	}
	mustPoll(t, ctx, `(() => { const tr = document.querySelector('#half [data-hui-carousel-track]'); return tr.scrollLeft >= tr.scrollWidth - tr.clientWidth - 1; })() && (`+dotsState+`)('half').current === 3`, "half scale Next did not reach end")
}

func TestE2E_CarouselNestedStaysOwn(t *testing.T) {
	slides := []CarouselSlide{{Content: carouselHTML("inner", 3, false)}}
	for range 4 {
		slides = append(slides, CarouselSlide{Content: render.Text("Outer")})
	}
	ctx := openBehavior(t, carouselLayout+string(Carousel(CarouselProps{Label: "Outer", ID: "outer", Slides: slides}, nil)), CarouselBehaviorName)
	mustEval(t, ctx, `[...document.querySelectorAll('#outer [data-hui-carousel-next]')].find(n => n.closest('[data-hui-carousel]').id === 'outer').click()`)
	mustPoll(t, ctx, `document.querySelector('#outer [data-hui-carousel-track]').scrollLeft >= 599`, "outer Next did not scroll")
	if carouselCurrent(t, ctx, "inner") != 0 || evalInto[map[string]float64](t, ctx, `(`+dotsState+`)('inner')`)["current"] != 0 {
		t.Error("outer Next moved inner carousel")
	}
	if evalInt(t, ctx, `[...document.querySelectorAll('#outer [data-hui-carousel-goto]')].filter(d => d.closest('[data-hui-carousel]').id === 'outer' && d.getAttribute('aria-current') === 'true').length`) != 1 {
		t.Error("outer carousel current dots != 1")
	}
}

// --- StepWizard ---

func wizardIslandPage(t *testing.T, current int, errors string) string {
	t.Helper()
	return `<div data-cui-signal="setup" data-cui-signal-mode="html">` + string(StepWizard(StepWizardProps{
		Action: "/__hui/setup", Current: current, ID: "setup",
		Steps:  []WizardStep{{Heading: "Source"}, {Heading: "Build"}},
		Island: Island{Endpoint: "/__hui/setup", Signal: "setup"}, Errors: render.HTML(errors),
	}, nil)) + `</div>`
}

func TestWizardSwapAnnouncesStep(t *testing.T) {
	answer := wizardIslandPage(t, 1, "")
	_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(answer))
		})
	}, WizardBehaviorName, "rpc")
	mustEval(t, ctx, `window.wizardStatusChanges = []; new MutationObserver(rs => rs.forEach(r => { if (r.target.matches?.('[data-hui-step-wizard-status]')) window.wizardStatusChanges.push(r.target.textContent); })).observe(document, {childList: true, subtree: true}); document.querySelector('[data-hui-step-wizard-action="next"]').click();`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.tagName === 'H2' && document.activeElement.textContent === 'Build'`, "focus did not land on new step heading")
	mustPoll(t, ctx, `window.wizardStatusChanges.includes('') && window.wizardStatusChanges.includes('Step 2 of 2')`, "new step not announced")
}

func TestE2E_WizardFailedSubmitFocusesTheSummary(t *testing.T) {
	summary := ValidationSummary(ValidationSummaryProps{ID: "setup-errors", Errors: []FieldError{{Message: "Pick a source"}}}, nil)
	answer := wizardIslandPage(t, 0, string(summary))
	_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(answer))
		})
	}, WizardBehaviorName)
	mustEval(t, ctx, `document.querySelector('[data-hui-step-wizard-action="next"]').click()`)
	mustPoll(t, ctx, `document.activeElement && document.activeElement.getAttribute('role') === 'alert'`, "focus did not land on summary")
	mustEval(t, ctx, `window.__huiWizStatusSaid = 0; new MutationObserver(() => window.__huiWizStatusSaid++).observe(document.querySelector('[data-hui-step-wizard-status]'), {childList: true, characterData: true, subtree: true}); document.querySelector('[data-hui-step-wizard-action="next"]').click();`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-form-errors]') !== null`, "failed answer did not arrive")
	if n := evalInt(t, ctx, `window.__huiWizStatusSaid`); n != 0 {
		t.Fatalf("failed submit re-said step %d times", n)
	}
}

func TestWizardNavDropsPendingFocus(t *testing.T) {
	chromedptest.Parallel(t)
	for _, pending := range []bool{true, false} {
		t.Run(fmt.Sprint("pending=", pending), func(t *testing.T) {
			received, release := make(chan struct{}, 1), make(chan struct{})
			dest := wizardIslandPage(t, 1, "")
			_, ctx := openBehaviorMux(t, wizardIslandPage(t, 0, ""), func(mux *http.ServeMux) {
				mux.HandleFunc("/__hui/setup", func(w http.ResponseWriter, r *http.Request) {
					received <- struct{}{}
					if pending {
						awaitRelease(r, release)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				})
				mux.HandleFunc("/other", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprint(w, `<main><div id="other">`+dest+`</div></main>`)
				})
			}, WizardBehaviorName, "rpc")
			t.Cleanup(func() { close(release) })
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`Promise.all(['rpc', 'headless-wizard'].map(n => window.__gofastr.loadModule(n)))`, chromedp.EvalAwaitPromise))
			mustEval(t, ctx, `window.__answered = false; const send = window.__gofastr.fetch; window.__gofastr.fetch = (...a) => send(...a).finally(() => { window.__answered = true; }); document.querySelector('[data-hui-step-wizard-action="next"]').click();`)
			waitSignal(t, received, 5*time.Second, "wizard did not submit")
			if !pending {
				mustPoll(t, ctx, `window.__answered`, "failed request did not finish")
			}
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/other')`),
				chromedp.Poll[chromedp.Void](`location.pathname === '/other' && document.getElementById('other') !== null`),
				chromedp.Evaluate[chromedp.Void](`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)))`, chromedp.EvalAwaitPromise),
			)
			if evalBool(t, ctx, `document.activeElement.matches('h2')`) {
				t.Fatal("unrelated navigation focused wizard heading")
			}
		})
	}
}

func TestE2E_StepWizardEnterInAFieldSubmitsNext(t *testing.T) {
	ctx := openBehavior(t, string(enterWizard(1)))
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('form').addEventListener('submit', (e) => { e.preventDefault(); window.__by = String(new FormData(e.target, e.submitter).getAll('wizard_action')); })`),
		chromedp.Focus(chromedp.ID(`wf`)),
		chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `window.__by !== undefined`, "Enter submitted nothing")
	if got := evalString(t, ctx, `window.__by`); got != "next" {
		t.Fatalf("Enter submitted %q, want next", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.ID(`wf`)), chromedp.KeyEvent("\t"))
	if got := evalString(t, ctx, `document.activeElement.value || document.activeElement.tagName`); got != "back" {
		t.Fatalf("Tab landed on %q, want back", got)
	}
}

const comboboxLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-combobox'])`

// --- Combobox Keyboard, Filter, Shortcuts, IME, Empty, Island, Pick ---

func TestE2E_ComboboxKeyboardContract(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "kb", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}, {Label: "Gamma"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	active := func() string {
		return evalString(t, ctx, `document.getElementById('kb').getAttribute('aria-activedescendant') || ''`)
	}
	mustClick(t, ctx, `#kb`)
	mustPoll(t, ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	if got := active(); got != "" {
		t.Fatalf("auto-open pre-highlighted %q", got)
	}
	for _, step := range []struct{ key, want string }{
		{"ArrowDown", "kb-listbox-opt-0"}, {"ArrowDown", "kb-listbox-opt-1"},
		{"ArrowUp", "kb-listbox-opt-0"}, {"ArrowUp", "kb-listbox-opt-2"},
		{"Home", "kb-listbox-opt-0"}, {"End", "kb-listbox-opt-2"},
	} {
		dispatchKey(t, ctx, `#kb`, step.key)
		if got := active(); got != step.want {
			t.Fatalf("%s highlighted %q, want %q", step.key, got, step.want)
		}
	}
	dispatchKey(t, ctx, `#kb`, "Enter")
	st := evalInto[[]string](t, ctx, `[document.getElementById('kb').value, document.getElementById('kb').getAttribute('aria-expanded'), document.activeElement.id]`)
	if st[0] != "Gamma" || st[1] != "false" || st[2] != "kb" {
		t.Fatalf("Enter state = %v, want [Gamma false kb]", st)
	}
	dispatchKey(t, ctx, `#kb`, "ArrowDown")
	mustPoll(t, ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'true'`, "ArrowDown did not reopen")
	dispatchKey(t, ctx, `#kb`, "Escape")
	mustPoll(t, ctx, `document.getElementById('kb').getAttribute('aria-expanded') === 'false' && document.getElementById('kb').value === 'Gamma'`, "first Escape failed")
	dispatchKey(t, ctx, `#kb`, "Escape")
	mustPoll(t, ctx, `document.getElementById('kb').value === ''`, "second Escape did not clear")
}

func TestE2E_ComboboxStaticFilterAndAnnouncement(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "st", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Deployment"}, {Label: "Docs"}, {Label: "Domain"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustClick(t, ctx, `#st`)
	mustPoll(t, ctx, `document.getElementById('st').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	mustEval(t, ctx, `(() => { const i = document.getElementById('st'); i.value = 'do'; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.getElementById('st-listbox-opt-0').hidden && !document.getElementById('st-listbox-opt-1').hidden && !document.getElementById('st-listbox-opt-2').hidden`, "filter did not hide Deployment")
	dispatchKey(t, ctx, "", "End")
	mustPoll(t, ctx, `document.getElementById('st').getAttribute('aria-activedescendant') === 'st-listbox-opt-2'`, "End highlighted hidden row")
	mustEval(t, ctx, `(() => { const i = document.getElementById('st'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-status]').textContent === '3 results'`, "count sentence missing")
}

func TestE2E_ShortcutChordFocusesTarget(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "sc", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Docs"}}}, nil)
	ctx := openBehavior(t, `<div data-hui-shortcut-focus="/" data-hui-shortcut-target="#sc">`+string(box)+`</div>`, NavigationBehaviorName)
	mustEval(t, ctx, `document.body.focus && document.body.focus(); document.dispatchEvent(new KeyboardEvent('keydown', {key:'/', bubbles:true, cancelable:true}))`)
	mustPoll(t, ctx, `document.activeElement === document.getElementById('sc')`, "chord did not focus target")
}

func TestE2E_ShortcutChordClicksTargetAndSkipsComposing(t *testing.T) {
	page := `<span data-hui-shortcut-hint="#go" data-hui-shortcut-click="?" data-hui-shortcut-target="#go">?</span><button type="button" id="go" onclick="window.__went=true">Go</button>`
	ctx := openBehavior(t, page, NavigationBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key:'?', bubbles:true, cancelable:true, isComposing:true}))`), chromedp.Sleep(100*time.Millisecond))
	if evalBool(t, ctx, `window.__went === true`) {
		t.Fatal("composing keydown fired chord")
	}
	mustEval(t, ctx, `document.dispatchEvent(new KeyboardEvent('keydown', {key:'?', bubbles:true, cancelable:true}))`)
	mustPoll(t, ctx, `window.__went === true`, "chord did not click target")
}

func TestE2E_ComboboxKeyboardSkipsFilteredOutRows(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "pick", Name: "pick", Label: "Pick a word", Options: []ComboboxOption{
		{Label: "Alpha", Value: "alpha"}, {Label: "Bravo", Value: "bravo"}, {Label: "Charlie", Value: "charlie"}, {Label: "Delta", Value: "delta"},
	}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustEval(t, ctx, `const el = document.getElementById('pick'); el.focus(); el.value = 'cha'; el.dispatchEvent(new Event('input', {bubbles: true}));`)
	mustPoll(t, ctx, `!document.getElementById('pick-listbox-opt-2').hidden && document.getElementById('pick-listbox-opt-0').hidden`, "filter did not reduce to Charlie")
	if got := evalString(t, ctx, `document.getElementById('pick').getAttribute('aria-activedescendant')`); got != "pick-listbox-opt-2" {
		t.Fatalf("after filter active = %q", got)
	}
	dispatchKey(t, ctx, "", "ArrowDown")
	dispatchKey(t, ctx, "", "ArrowDown")
	if evalString(t, ctx, `document.getElementById('pick').getAttribute('aria-activedescendant')`) != "pick-listbox-opt-2" || evalBool(t, ctx, `document.getElementById('pick-listbox-opt-2').hidden`) {
		t.Fatal("ArrowDown x2 walked onto hidden row")
	}
	dispatchKey(t, ctx, "", "Enter")
	if evalString(t, ctx, `document.getElementById('pick').value`) != "charlie" || evalString(t, ctx, `document.getElementById('pick').getAttribute('aria-expanded')`) != "false" {
		t.Fatal("Enter did not pick Charlie and collapse")
	}
}

func TestE2E_ComboboxSkipsComposingKeys(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "ime", Name: "city", Label: "City", Options: []ComboboxOption{{Label: "Tokyo"}, {Label: "Kyoto"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustClick(t, ctx, `#ime`)
	mustPoll(t, ctx, `document.getElementById('ime').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	dispatchKey(t, ctx, `#ime`, "ArrowDown")
	mustPoll(t, ctx, `document.getElementById('ime').getAttribute('aria-activedescendant') === 'ime-listbox-opt-0'`, "ArrowDown did not highlight opt-0")
	if echo := evalString(t, ctx, `(() => { var seen = null, i = document.getElementById('ime'), f = e => { seen = e.isComposing; }; i.addEventListener('keydown', f); i.dispatchEvent(new KeyboardEvent('keydown', {key:'Shift', bubbles:true, isComposing:true})); i.removeEventListener('keydown', f); return String(seen); })()`); echo != "true" {
		t.Skipf("browser drops isComposing (%q)", echo)
	}
	got := evalInto[struct {
		Value, Active string
		Prevented     bool
	}](t, ctx, `(() => { var i = document.getElementById('ime'); i.dispatchEvent(new CompositionEvent('compositionstart', {bubbles:true})); i.value = 'きょうと'; var down = new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true, isComposing:true}); i.dispatchEvent(down); var enter = new KeyboardEvent('keydown', {key:'Enter', bubbles:true, cancelable:true, isComposing:true}); i.dispatchEvent(enter); return {Value: i.value, Active: i.getAttribute('aria-activedescendant'), Prevented: down.defaultPrevented || enter.defaultPrevented}; })()`)
	if got.Value != "きょうと" || got.Active != "ime-listbox-opt-0" || got.Prevented {
		t.Fatalf("composing keys drove combobox: %+v", got)
	}
	dispatchKey(t, ctx, `#ime`, "Enter")
	mustPoll(t, ctx, `document.getElementById('ime').value === 'Tokyo'`, "plain Enter did not pick active option")
}

func TestE2E_ComboboxEscapeStaysInListbox(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "esc", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Alpha"}, {Label: "Beta"}}}, nil)
	ctx := openBehavior(t, string(Disclosure(DisclosureProps{ID: "wrap", Summary: "Filters", Content: box, Open: true}, nil)), ComboboxBehaviorName, DisclosureBehaviorName)
	mustClick(t, ctx, `#esc`)
	mustPoll(t, ctx, `document.getElementById('esc').getAttribute('aria-expanded') === 'true'`, "focus did not open listbox")
	dispatchKey(t, ctx, `#esc`, "Escape")
	if st := evalInto[struct {
		Expanded string
		Open     bool
	}](t, ctx, `({expanded: document.getElementById('esc').getAttribute('aria-expanded'), open: document.getElementById('wrap').open})`); st.Expanded != "false" || !st.Open {
		t.Fatalf("first Escape state = %+v, want false/true", st)
	}
	dispatchKey(t, ctx, `#esc`, "Escape")
	if evalBool(t, ctx, `document.getElementById('wrap').open`) {
		t.Fatal("second Escape did not reach disclosure")
	}
}

func TestE2E_ComboboxEmptyMessageOnNoMatches(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "emp", Name: "q", Label: "Search", EmptyText: "No matching items", Options: []ComboboxOption{{Label: "Select"}, {Label: "Switch"}}}, nil)
	ctx := openBehavior(t, string(box), ComboboxBehaviorName)
	mustClick(t, ctx, `#emp`)
	mustEval(t, ctx, `(() => { const i = document.getElementById('emp'); i.value = 'zzz'; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `(() => { const i = document.getElementById('emp'), lb = document.getElementById('emp-listbox'), empty = document.querySelector('[data-hui-combobox-empty]'), st = document.querySelector('[data-hui-combobox-status]'); return lb.hidden && empty && !empty.hidden && empty.textContent === 'No matching items' && i.getAttribute('aria-expanded') === 'false' && st && st.textContent === 'No matching items'; })()`, "zero-match empty message wrong")
	mustClick(t, ctx, `[data-hui-combobox-empty]`)
	mustPoll(t, ctx, `document.getElementById('emp').value === 'zzz' && !document.querySelector('[data-hui-combobox-empty]').hidden && document.activeElement === document.getElementById('emp')`, "clicking empty message broke state")
	dispatchKey(t, ctx, `#emp`, "Escape")
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-empty]').hidden && document.getElementById('emp').getAttribute('aria-expanded') === 'false' && document.getElementById('emp').value === 'zzz'`, "Escape did not hide empty panel")
	mustEval(t, ctx, `(() => { const i = document.getElementById('emp'); i.value = ''; i.dispatchEvent(new Event('input', {bubbles: true})); })()`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-empty]').hidden && !document.getElementById('emp-listbox').hidden`, "clearing query did not reopen listbox")
}

func TestE2E_ComboboxIslandInitialOptionsThenRPC(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "hub", Name: "q", Label: "Jump", Island: &Island{Endpoint: "/hub/search", Signal: "hub-res"},
		NoScriptAction: "/search", DebounceMS: 10, Inline: true, Options: []ComboboxOption{{Label: "Recent invoice"}, {Label: "Settings"}}}, nil)
	var hits atomic.Int32
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/hub/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("hub-listbox", []ComboboxOption{{Label: "Invoice #42"}}, nil)))
		})
	}, ComboboxBehaviorName)
	mustClick(t, ctx, `#hub`)
	mustPoll(t, ctx, `document.getElementById('hub').getAttribute('aria-expanded') === 'true' && !document.getElementById('hub-listbox').hidden`, "focus did not reveal SSR options")
	if hits.Load() != 0 {
		t.Fatalf("hits before typing = %d", hits.Load())
	}
	dispatchKey(t, ctx, `#hub`, "ArrowDown")
	mustPoll(t, ctx, `document.getElementById('hub').getAttribute('aria-activedescendant') === 'hub-listbox-opt-0'`, "ArrowDown failed")
	mustSendKeys(t, ctx, `#hub`, "42")
	mustPoll(t, ctx, `document.querySelector('#hub-listbox [data-value="Invoice #42"]') !== null && document.querySelector('#hub-listbox [data-value="Settings"]') === null`, "RPC results did not swap in")
	mustPoll(t, ctx, `document.getElementById('hub').getAttribute('aria-activedescendant') === ''`, "stale active descendant remained")
	dispatchKey(t, ctx, `#hub`, "Enter")
	if got := evalString(t, ctx, `document.getElementById('hub').value`); got != "42" || hits.Load() == 0 {
		t.Fatalf("after Enter value=%q hits=%d", got, hits.Load())
	}
}

func TestE2E_ComboboxIslandEmptyHTMLThenRPC(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "emp", Name: "q", Label: "Search", Island: &Island{Endpoint: "/emp/search", Signal: "emp-res"},
		NoScriptAction: "/search", DebounceMS: 10, Inline: true, EmptyHTML: render.HTML(`<li role="option" aria-disabled="true" id="emp-empty">Type to search…</li>`)}, nil)
	var hits atomic.Int32
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/emp/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("emp-listbox", []ComboboxOption{{Label: "Billing"}}, nil)))
		})
	}, ComboboxBehaviorName)
	mustClick(t, ctx, `#emp`)
	mustPoll(t, ctx, `!document.getElementById('emp-listbox').hidden && document.getElementById('emp-empty') !== null`, "EmptyHTML not shown")
	if evalString(t, ctx, `document.querySelector('[data-hui-combobox-status]').textContent`) != "" || hits.Load() != 0 {
		t.Fatal("EmptyHTML announced or fetched prematurely")
	}
	mustSendKeys(t, ctx, `#emp`, "bi")
	mustPoll(t, ctx, `document.querySelector('#emp-listbox [data-value="Billing"]') !== null && document.getElementById('emp-empty') === null`, "RPC did not replace EmptyHTML")
}

func TestE2E_ComboboxRepeatedEmptyIslandResults(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "lookup", Name: "q", Label: "Search", EmptyText: "Nothing here",
		Island: &Island{Endpoint: "/lookup", Signal: "lookup-result"}, NoScriptAction: "/search", DebounceMS: 10}, nil)
	var hits atomic.Int32
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/lookup", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(ComboboxRows("lookup-listbox", nil, nil)))
		})
	}, ComboboxBehaviorName)
	for n, key := range []string{"x", "y"} {
		mustSendKeys(t, ctx, `#lookup`, key)
		mustPollf(t, ctx, `document.querySelector('[data-hui-combobox-status]').textContent==='Nothing here' && !document.querySelector('[data-hui-combobox-empty]').hidden && document.getElementById('lookup-listbox').hidden && document.getElementById('lookup').getAttribute('aria-expanded')==='false'`, "empty response %d failed", n+1)
		if hits.Load() != int32(n+1) {
			t.Fatalf("hits = %d, want %d", hits.Load(), n+1)
		}
	}
}

func TestE2E_ComboboxDismissedIslandResults(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "lookup", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Recent"}},
		Island: &Island{Endpoint: "/lookup", Signal: "lookup-result"}, NoScriptAction: "/search", DebounceMS: 10}, nil)
	release := make(chan struct{})
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/lookup", func(w http.ResponseWriter, r *http.Request) {
			if !awaitRelease(r, release) {
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(ComboboxRows("lookup-listbox", []ComboboxOption{{Label: "Late"}}, nil)))
		})
	}, ComboboxBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID("lookup"), "a"), chromedp.KeyEvent(kb.Escape))
	close(release)
	mustPoll(t, ctx, `document.querySelector('#lookup-listbox [data-value="Late"]') !== null`, "late rows never arrived")
	if got := evalString(t, ctx, `[document.activeElement.value,document.activeElement.getAttribute('aria-expanded'),document.getElementById('lookup-listbox').hidden].join(',')`); got != "a,false,true" {
		t.Errorf("late response after Escape: %q", got)
	}
	mustSendKeys(t, ctx, `#lookup`, "b")
	mustPoll(t, ctx, `document.activeElement.getAttribute('aria-expanded') === 'true'`, "new query did not reopen")
}

func TestComboboxUpStartsAtLast(t *testing.T) {
	chromedptest.Parallel(t)
	for _, n := range []int{1, 2, 4} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			opts := make([]ComboboxOption, n)
			for i := range opts {
				opts[i].Label = fmt.Sprintf("Choice %d", i)
			}
			ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "up", Name: "q", Label: "Search", Options: opts}, nil)), ComboboxBehaviorName)
			mustClick(t, ctx, `#up`)
			dispatchKey(t, ctx, `#up`, "ArrowUp")
			if got, want := evalString(t, ctx, `document.getElementById('up').getAttribute('aria-activedescendant')`), fmt.Sprintf("up-listbox-opt-%d", n-1); got != want {
				t.Fatalf("ArrowUp selected %q, want %q", got, want)
			}
		})
	}
}

func TestComboboxEnterNeverSubmits(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "search", Name: "q", Label: "Search", Island: &Island{Endpoint: "/results", Signal: "results"}, NoScriptAction: "/search"}, nil)
	_, ctx := openBehaviorMux(t, string(box), func(mux *http.ServeMux) {
		mux.HandleFunc("/results", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("search-listbox", []ComboboxOption{{Label: "Docs", Href: "/docs"}}, nil)))
		})
	}, ComboboxBehaviorName)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__submits = 0; document.querySelector('form').addEventListener('submit', e => { e.preventDefault(); window.__submits++; });`),
		chromedp.Click(chromedp.ID(`search`)), chromedp.SendKeys(chromedp.ID(`search`), "docs"),
	)
	mustPoll(t, ctx, `!!document.querySelector('#search-listbox [role="option"]')`, "island results never arrived")
	for _, state := range []string{"open", "closed", "empty"} {
		t.Run(state, func(t *testing.T) {
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`(() => { const input = document.getElementById('search'); input.removeAttribute('aria-activedescendant'); input.setAttribute('aria-expanded', '`+state+`' === 'closed' ? 'false' : 'true'); if ('`+state+`' === 'empty') document.getElementById('search-listbox').replaceChildren(); })()`),
				chromedptest.PressEnter(),
			)
			if n := evalInt(t, ctx, `window.__submits`); n != 0 {
				t.Fatalf("Enter submitted no-script form %d times", n)
			}
		})
	}
}

func TestComboboxClearStaysClosed(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "clear", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Juniper"}, {Label: "Maple"}}}, nil)), ComboboxBehaviorName)
	for _, q := range []string{"jun", "map"} {
		chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`clear`)), chromedp.SendKeys(chromedp.ID(`clear`), q),
			chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('clear'); window.clears = 0; i.addEventListener('input', () => window.clears++, {once: true}); for (const _ of [1, 2]) i.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true})); })()`))
		if !evalBool(t, ctx, `document.getElementById('clear').value === '' && document.getElementById('clear').getAttribute('aria-expanded') === 'false' && !document.getElementById('clear').getAttribute('aria-activedescendant') && document.getElementById('clear-listbox').hidden && window.clears === 1`) {
			t.Fatalf("second Escape for %q reopened list", q)
		}
	}
}

func TestComboboxRetainedDismissedStaysClosedOnRescan(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "retained", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Juniper"}, {Label: "Maple"}}}, nil)), ComboboxBehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`retained`)), chromedp.SendKeys(chromedp.ID(`retained`), "jun"),
		chromedp.Evaluate[chromedp.Void](`(() => { const i = document.getElementById('retained'); i.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true})); window.replayed = 0; i.addEventListener('input', () => window.replayed++); window.__gofastr._moduleScanners['headless-combobox'](document); })()`))
	if !evalBool(t, ctx, `document.getElementById('retained').value === 'jun' && document.getElementById('retained').getAttribute('aria-expanded') === 'false' && document.getElementById('retained-listbox').hidden && window.replayed === 0`) {
		t.Fatal("rescan reopened dismissed combobox")
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`retained`)), chromedp.SendKeys(chromedp.ID(`retained`), "zzz"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners['headless-combobox'](document)`))
	if !evalBool(t, ctx, `document.getElementById('retained').getAttribute('aria-expanded') === 'false' && document.getElementById('retained-listbox').hidden && document.querySelector('[data-hui-combobox-empty]')?.hidden === false`) {
		t.Fatal("rescan broke zero-match empty state")
	}
}

func TestE2E_ComboboxEnterDuringCompositionDoesNotPick(t *testing.T) {
	chromedptest.Parallel(t)
	for _, c := range []struct{ name, init string }{
		{"isComposing", `{key: 'Enter', isComposing: true, bubbles: true, cancelable: true}`},
		{"keyCode 229", `{key: 'Enter', keyCode: 229, bubbles: true, cancelable: true}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "ime", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Tokyo"}, {Label: "Kyoto"}}}, nil)), ComboboxBehaviorName)
			mustClick(t, ctx, `#ime`)
			if got := evalString(t, ctx, `(() => { const i = document.getElementById('ime'); i.value = 'to'; i.dispatchEvent(new Event('input', {bubbles: true})); i.dispatchEvent(new KeyboardEvent('keydown', {key: 'ArrowDown', bubbles: true, cancelable: true})); const picked = !!i.getAttribute('aria-activedescendant'); i.dispatchEvent(new KeyboardEvent('keydown', `+c.init+`)); return picked + '|' + i.value; })()`); got != "true|to" {
				t.Fatalf("got %q, want true|to", got)
			}
		})
	}
}

func TestComboboxIMEKeepsEscape(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "ime", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Cedar"}}}, nil)), ComboboxBehaviorName)
	for _, comp := range []string{`isComposing: true`, `isComposing: false, keyCode: 229`} {
		mustClick(t, ctx, `#ime`)
		if !evalBool(t, ctx, `(() => { const i = document.getElementById('ime'), e = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true, `+comp+`}); i.dispatchEvent(e); return !e.defaultPrevented && i.getAttribute('aria-expanded') === 'true' && !document.getElementById('ime-listbox').hidden; })()`) {
			t.Errorf("Escape consumed IME key (%s)", comp)
		}
	}
}

func TestComboboxIMEKeepsSurfaces(t *testing.T) {
	chromedptest.Parallel(t)
	for _, surface := range []string{"disclosure", "drawer"} {
		for _, comp := range []string{`isComposing: true`, `isComposing: false, keyCode: 229`} {
			for _, expanded := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/open=%t", surface, comp, expanded), func(t *testing.T) {
					comboboxIMEKeepsSurface(t, surface, comp, expanded)
				})
			}
		}
	}
}

func comboboxIMEKeepsSurface(t *testing.T, surface, comp string, expanded bool) {
	combo := Combobox(ComboboxProps{ID: "ime", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Birch"}}}, nil)
	body := string(Disclosure(DisclosureProps{ID: "surface", Open: true, Summary: render.Text("Options"), Content: combo}, nil))
	if surface == "drawer" {
		body = `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/editor","intercept":{"from":"/","as":"drawer"}}]</script><a id="open-drawer" href="/editor">Edit</a>`
	}
	b := startBehaviorServer(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/editor", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Overlay", "drawer")
			fmt.Fprint(w, render.Tag("section", map[string]string{"id": "surface"}, combo))
		})
	})
	ctx := behaviorPage(t, b)
	if surface == "drawer" {
		chromedptest.MustDo(t, ctx, chromedp.Click(`#open-drawer`), chromedp.WaitVisible(`#surface`))
	}
	mustPoll(t, ctx, modLoadedExpr(ComboboxBehaviorName), "combobox did not load")
	if surface == "disclosure" {
		mustPoll(t, ctx, modLoadedExpr(DisclosureBehaviorName), "disclosure did not load")
	}
	mustFocus(t, ctx, `#ime`)
	if !evalBool(t, ctx, fmt.Sprintf(`(() => { const i = document.getElementById('ime'), l = document.getElementById('ime-listbox'); i.value = 'しらかば'; i.setAttribute('aria-expanded', '%t'); l.hidden = !%t; const e = new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true, %s}); i.dispatchEvent(e); const s = document.getElementById('surface'); return !e.defaultPrevented && i.isConnected && document.activeElement === i && i.value === 'しらかば' && i.getAttribute('aria-expanded') === '%t' && l.hidden === !%t && !!s && (s.tagName !== 'DETAILS' || s.open); })()`, expanded, expanded, comp, expanded, expanded)) {
		t.Fatal("IME Escape disturbed surface or combobox")
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('ime').value = ''; document.getElementById('ime').focus();`),
		chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.Escape),
		chromedp.Poll[chromedp.Void](`document.getElementById('ime').getAttribute('aria-expanded') === 'false' && !!document.getElementById('surface')`),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Poll[chromedp.Void](`!document.getElementById('surface') || document.getElementById('surface').open === false`),
	)
}

func TestComboboxMiddleClickOpensTab(t *testing.T) {
	b, ctx := openBehaviorMux(t, string(Combobox(ComboboxProps{ID: "links", Name: "q", Label: "Search",
		Options: []ComboboxOption{{Label: "Birch", Href: "/birch?view=tree#leaves", Meta: "Tree"}}}, nil)), nil, ComboboxBehaviorName)
	mustClick(t, ctx, `#links`)
	mustEval(t, ctx, `window.picks = 0; window.__gofastr.navigate = () => window.picks++;`)
	pt := evalInto[struct{ X, Y float64 }](t, ctx, `(() => { const box = document.querySelector('#links-listbox [role="option"] span').getBoundingClientRect(); return {X: box.x + box.width / 2, Y: box.y + box.height / 2}; })()`)
	if dir := os.Getenv("GOFASTR_SCREENSHOT_DIR"); dir != "" {
		var img []byte
		chromedptest.MustDo(t, ctx, chromedptest.Into(&img, chromedp.FullScreenshot(90)))
		if err := os.WriteFile(filepath.Join(dir, "combobox-links.png"), img, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	opened := watchOpenedTarget(waitCtx, b.srv.URL+"/birch?view=tree#leaves")
	chromedptest.MustDo(t, ctx,
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMousePressed, X: pt.X, Y: pt.Y, Button: input.MouseButtonMiddle, ClickCount: 1}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseReleased, X: pt.X, Y: pt.Y, Button: input.MouseButtonMiddle, ClickCount: 1}),
	)
	select {
	case tid := <-opened:
		if tid == "" {
			t.Fatal("middle-click did not open destination")
		}
		defer chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: tid})
			return err
		}))
	case <-waitCtx.Done():
		t.Fatal("middle-click did not open destination")
	}
	if !evalBool(t, ctx, `window.picks === 0 && document.getElementById('links').value === '' && document.activeElement.id === 'links' && document.querySelector('#links-listbox a[role="option"]').tabIndex === -1`) {
		t.Fatal("native navigation changed combobox state")
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown), chromedptest.PressEnter(), chromedp.Poll[chromedp.Void](`window.picks === 1 && document.getElementById('links').value === 'Birch'`))
}

func watchOpenedTarget(ctx context.Context, u string) <-chan target.ID {
	opened := make(chan target.ID, 1)
	chromedp.ListenBrowser(ctx, func(ev any) {
		var info *target.Info
		switch e := ev.(type) {
		case *target.EventTargetCreated:
			info = e.TargetInfo
		case *target.EventTargetInfoChanged:
			info = e.TargetInfo
		}
		if info != nil && info.URL == u {
			select {
			case opened <- info.TargetID:
			default:
			}
		}
	})
	return opened
}

func TestComboboxKeepsModifiedLinks(t *testing.T) {
	ctx := openBehavior(t, string(Combobox(ComboboxProps{ID: "links", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Cedar", Href: "/cedar"}}}, nil)), ComboboxBehaviorName)
	mustEval(t, ctx, `window.picks = 0; window.__gofastr.navigate = () => window.picks++;`)
	for _, mods := range []string{`metaKey: true`, `ctrlKey: true`, `shiftKey: true`, `altKey: true`, `button: 1`, `button: 2`} {
		if !evalBool(t, ctx, `(() => { const e = new MouseEvent('click', {bubbles: true, cancelable: true, `+mods+`}); let p; window.addEventListener('click', ev => { p = ev.defaultPrevented; ev.preventDefault(); }, {once: true}); document.querySelector('#links-listbox [role="option"] span').dispatchEvent(e); return !p && window.picks === 0 && document.getElementById('links').value === ''; })()`) {
			t.Errorf("combobox consumed modified link (%s)", mods)
		}
	}
	if !evalBool(t, ctx, `(() => { const e = new MouseEvent('click', {bubbles: true, cancelable: true}); document.querySelector('#links-listbox [role="option"]').dispatchEvent(e); return e.defaultPrevented && window.picks === 1 && document.getElementById('links').value === 'Cedar'; })()`) {
		t.Error("primary click did not pick option")
	}
}

func TestE2E_ComboboxPickInsideAForm(t *testing.T) {
	box := Combobox(ComboboxProps{ID: "pc", Name: "q", Label: "Customer", Island: &Island{Endpoint: "/opts", Signal: "pick-pc"},
		Pick: &ComboboxPick{Name: "customer_id", Value: "c1", Label: "Ada"}, Options: []ComboboxOption{{Value: "c1", Label: "Ada"}}}, nil)
	_, ctx := openBehaviorMux(t, `<form id="host">`+string(box)+`</form>`, func(mux *http.ServeMux) {
		mux.HandleFunc("/opts", func(w http.ResponseWriter, r *http.Request) {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			opts := []ComboboxOption{{Value: "c1", Label: "Ada"}, {Value: "c2", Label: "Grace"}}
			if q := strings.ToLower(body["q"]); q != "" {
				var keep []ComboboxOption
				for _, o := range opts {
					if strings.Contains(strings.ToLower(o.Label), q) {
						keep = append(keep, o)
					}
				}
				opts = keep
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(ComboboxRows("pc-listbox", opts, nil)))
		})
	}, ComboboxBehaviorName)
	if got := evalString(t, ctx, `JSON.stringify(Object.fromEntries(new FormData(document.getElementById('host'))))`); got != `{"customer_id":"c1"}` {
		t.Fatalf("host form submits %s", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`#pc`)), chromedp.SendKeys(chromedp.CSS(`#pc`), "gr"))
	mustPoll(t, ctx, `document.querySelector('#pc-listbox [data-value="c2"]') !== null && document.querySelector('#pc-listbox [data-value="c1"]') === null`, "search rows never swapped in")
	mustClick(t, ctx, `#pc-listbox [data-value="c2"]`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-value]').value === 'c2' && document.getElementById('pc').value === 'Grace'`, "click did not pick Grace")
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.CSS(`#pc`), "zz"), chromedp.Evaluate[chromedp.Void](`document.getElementById('pc').blur()`))
	mustPoll(t, ctx, `document.getElementById('pc').value === 'Grace' && document.querySelector('[data-hui-combobox-value]').value === 'c2'`, "unpicked typing did not revert")
	mustEval(t, ctx, `const i = document.getElementById('pc'); i.focus(); i.value = ''; i.blur();`)
	mustPoll(t, ctx, `document.querySelector('[data-hui-combobox-value]').value === ''`, "emptied picker kept value")
}

// --- MultiSelect ---

func multiSelectBody() string {
	return `<form id="f" method="post" action="/submit">` + string(MultiSelect(MultiSelectProps{
		ID: "ms", Name: "langs", Label: "Pick languages", Placeholder: "No languages selected",
		Options: []MultiSelectOption{{Value: "go", Label: "Go", Selected: true}, {Value: "cpp", Label: "C++"}, {Value: "csharp", Label: "C Sharp"}},
	}, nil)) + `</form>`
}

func TestE2E_MultiSelectChipsFollowCheckboxes(t *testing.T) {
	ctx := openBehavior(t, multiSelectBody(), MultiSelectBehaviorName, DisclosureBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('#ms [data-hui-multiselect-chip]').length === 1`, "initial chip missing")
	readChips := `Array.from(document.querySelectorAll('#ms [data-hui-multiselect-chip-text]')).map(s => s.textContent)`
	if chips := evalInto[[]string](t, ctx, readChips); len(chips) != 1 || chips[0] != "Go" {
		t.Fatalf("initial chips = %v", chips)
	}
	mustEval(t, ctx, `document.getElementById('ms-opt-1').click()`)
	if chips := evalInto[[]string](t, ctx, readChips); len(chips) != 2 || chips[1] != "C++" {
		t.Fatalf("chips after C++ = %v", chips)
	}
	mustEval(t, ctx, `document.querySelector('#ms [data-hui-multiselect-remove]').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('#ms [data-hui-multiselect-chip]').length === 1`, "chip remove failed")
	if evalBool(t, ctx, `document.getElementById('ms-opt-0').checked`) {
		t.Fatal("removed chip option still checked")
	}
}

func TestE2E_MultiSelectSubmitsAsAPlainForm(t *testing.T) {
	var mu sync.Mutex
	var forms []url.Values
	mux := http.NewServeMux()
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		mu.Lock()
		forms = append(forms, r.PostForm)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><body><main><span id="ready">ready</span>%s</main></body></html>`, multiSelectBody())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := behaviorBrowserCtx(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('ms-opt-1').checked = true; document.getElementById('f').submit()`))
	for range 20 {
		mu.Lock()
		n := len(forms)
		mu.Unlock()
		if n > 0 {
			break
		}
		mustEval(t, ctx, `1`)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(forms) != 1 || len(forms[0]["langs"]) != 2 || forms[0]["langs"][0] != "go" || forms[0]["langs"][1] != "cpp" {
		t.Fatalf("submitted forms = %v", forms)
	}
}

func TestE2E_MultiSelectChipRemovesItsOwnOption(t *testing.T) {
	field := func() string {
		return string(MultiSelect(MultiSelectProps{Name: "langs", Label: "Pick languages",
			Options: []MultiSelectOption{{Value: "go", Label: "Go", Selected: true}, {Value: "cpp", Label: "C++", Selected: true}}}, nil))
	}
	ctx := openBehavior(t, `<form id="f1">`+field()+`</form><form id="f2">`+field()+`</form>`, MultiSelectBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('#f2 [data-hui-multiselect-remove]').length === 2`, "f2 chips missing")
	mustEval(t, ctx, `document.querySelectorAll('#f2 [data-hui-multiselect-remove]')[1].click()`)
	mustPoll(t, ctx, `[...document.querySelectorAll('input[type=checkbox]')].map(c => c.checked ? '1' : '0').join('') === '1110'`, "f2 chip unchecked wrong form")
}

func TestE2E_MultiSelectChipRemoveKeepsFocus(t *testing.T) {
	ctx := openBehavior(t, string(MultiSelect(MultiSelectProps{ID: "ms", Name: "langs", Label: "Pick languages",
		Options: []MultiSelectOption{{Value: "go", Label: "Go", Selected: true}, {Value: "rust", Label: "Rust", Selected: true}}}, nil)), MultiSelectBehaviorName)
	mustPoll(t, ctx, `document.querySelectorAll('#ms [data-hui-multiselect-remove]').length === 2`, "chips missing")
	press := `(() => { var b = document.querySelector('#ms [data-hui-multiselect-remove]'); b.focus(); b.click(); var a = document.activeElement; return a.getAttribute('data-hui-multiselect-remove') || a.tagName; })()`
	if first, second := evalString(t, ctx, press), evalString(t, ctx, press); first != "ms-opt-1" || second != "SUMMARY" {
		t.Errorf("chip remove focus = (%q, %q), want (ms-opt-1, SUMMARY)", first, second)
	}
}

func TestE2E_FullscreenDetachReleasesScrollLock(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	markup := string(Fullscreen(FullscreenProps{
		ID:    "fs-detach",
		Title: "Detach scroll lock",
	}, nil, render.HTML(`<p>body</p>`)))

	b := startBehaviorServer(t, markup)
	ctx := behaviorPage(t, b)

	if !pollTrue(ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-fullscreen'])`) {
		t.Fatal("headless-fullscreen did not load")
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#fs-detach [data-hui-fullscreen-trigger]`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__gofastr.doc.scrollLocked() === true && document.documentElement.style.overflow === 'hidden'`) {
		t.Fatal("opening fullscreen did not lock scroll")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('fs-detach').remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate')); true`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `window.__gofastr.doc.scrollLocked() === false && document.documentElement.style.overflow === ''`) {
		t.Fatal("detaching open fullscreen panel leaked scroll lock")
	}
}

func TestE2E_ComboboxAutoHighlightAndFetchOnFocus(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	mustRefuse(t, "FetchOnFocus without Island", func() {
		Combobox(ComboboxProps{ID: "bad", Name: "q", Label: "Search", FetchOnFocus: true, Options: []ComboboxOption{{Label: "One"}}}, nil)
	})
	box := Combobox(ComboboxProps{
		ID: "cmd", Name: "q", Label: "Quick open", Inline: true,
		AutoHighlight: true, FetchOnFocus: true, DebounceMS: 20,
		EmptyHTML: render.HTML(`<li role="option" aria-disabled="true" id="cmd-empty">Loading…</li>`),
		Island:    &Island{Endpoint: "/cmd/search", Signal: "cmd-res"}, NoScriptAction: "/search",
	}, nil)
	staticBox := Combobox(ComboboxProps{
		ID: "st", Name: "sq", Label: "Static", AutoHighlight: true,
		Options: []ComboboxOption{{Label: "Docs", Disabled: true}, {Label: "Examples"}},
	}, nil)
	var hits atomic.Int32
	hold := make(chan struct{})
	var holdNext atomic.Bool
	_, ctx := openBehaviorMux(t, string(box)+string(staticBox), func(mux *http.ServeMux) {
		mux.HandleFunc("/cmd/search", func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if holdNext.Load() {
				<-hold
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(ComboboxRows("cmd-listbox", []ComboboxOption{
				{Label: "Section header", Disabled: true},
				{Label: "Settings"},
				{Label: "Billing"},
			}, nil)))
		})
	}, ComboboxBehaviorName)
	// FetchOnFocus fetches even with EmptyHTML and highlights first enabled option.
	mustClick(t, ctx, `#cmd`)
	mustPoll(t, ctx, `document.getElementById('cmd').getAttribute('aria-activedescendant') === 'cmd-listbox-opt-1' && document.getElementById('cmd-listbox-opt-1')?.classList.contains('is-active')`, "focus did not fetch and auto-highlight first enabled option")
	if hits.Load() == 0 {
		t.Fatal("FetchOnFocus never requested the island")
	}
	// Typing a new query clears the stale highlight immediately while request is pending,
	// and an earlier RPC arriving during the debounce window cannot restore it.
	holdNext.Store(true)
	mustEval(t, ctx, `(() => {
		const i = document.getElementById('cmd');
		i.value = 'bil';
		i.dispatchEvent(new Event('input', {bubbles: true}));
		window.__gofastr.setSignal('cmd-res', '<li role="option" id="cmd-stale" data-value="Earlier">Earlier</li>');
	})()`)
	mustPoll(t, ctx, `!!document.getElementById('cmd-stale')`, "stale signal never painted")
	if got := evalString(t, ctx, `document.getElementById('cmd').getAttribute('aria-activedescendant')`); got != "" {
		t.Fatalf("stale active descendant restored during debounce: %q", got)
	}
	dispatchKey(t, ctx, `#cmd`, "Enter")
	if got := evalString(t, ctx, `document.getElementById('cmd').value`); got != "bil" {
		t.Fatalf("Enter picked stale option during debounce: %q", got)
	}
	// After debounce expires while the RPC is still pending, blur+refocus must not restore the stale highlight.
	time.Sleep(40 * time.Millisecond)
	mustEval(t, ctx, `(() => { const i = document.getElementById('cmd'); i.blur(); i.focus(); })()`)
	if got := evalString(t, ctx, `document.getElementById('cmd').getAttribute('aria-activedescendant')`); got != "" {
		t.Fatalf("blur+refocus during pending RPC restored stale highlight: %q", got)
	}
	close(hold)
	mustPoll(t, ctx, `document.getElementById('cmd').getAttribute('aria-activedescendant') === 'cmd-listbox-opt-1'`, "completed query did not re-highlight")
	// Two synchronous signal swaps keep .is-active and aria-activedescendant in sync.
	mustEval(t, ctx, `(() => {
		window.__gofastr.setSignal('cmd-res', '<li role="option" id="cmd-a" data-value="Alpha">Alpha</li>');
		window.__gofastr.setSignal('cmd-res', '<li role="option" id="cmd-b" data-value="Beta">Beta</li>');
	})()`)
	mustPoll(t, ctx, `document.getElementById('cmd').getAttribute('aria-activedescendant') === 'cmd-b' && document.getElementById('cmd-b')?.classList.contains('is-active')`, "batched signal swap desynchronized aria-activedescendant")
	dispatchKey(t, ctx, `#cmd`, "Enter")
	mustPoll(t, ctx, `document.getElementById('cmd').value === 'Beta'`, "Enter did not pick auto-highlighted option")
	// Tab away while RPC is pending, let fresh results land while dismissed, then refocus.
	mustEval(t, ctx, `(() => {
		const i = document.getElementById('cmd');
		i.focus();
		i.value = 'tab';
		i.dispatchEvent(new Event('input', {bubbles: true}));
		i.dispatchEvent(new KeyboardEvent('keydown', {key: 'Tab', bubbles: true, cancelable: true}));
		i.blur();
	})()`)
	time.Sleep(40 * time.Millisecond)
	mustEval(t, ctx, `window.__gofastr.setSignal('cmd-res', '<li role="option" id="cmd-fresh" data-value="Fresh">Fresh</li>')`)
	mustPoll(t, ctx, `!!document.getElementById('cmd-fresh')`, "fresh signal never painted")
	mustClick(t, ctx, `#cmd`)
	mustPoll(t, ctx, `document.getElementById('cmd').getAttribute('aria-activedescendant') === 'cmd-fresh'`, "refocus after dismissed pending RPC did not highlight fresh result")
	// Static filtering skips disabled matches and highlights the next enabled option.
	mustClick(t, ctx, `#st`)
	mustSendKeys(t, ctx, `#st`, "s")
	mustPoll(t, ctx, `document.getElementById('st').getAttribute('aria-activedescendant') === 'st-listbox-opt-1'`, "static filter highlighted disabled option")
}

func TestE2E_TableRowClickDelegatesToPrimaryLink(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	nested := Table(TableProps{
		Caption: "Subitems",
		Footer:  render.HTML(`<nav><a id="nested-page" href="/sub?p=2">2</a></nav>`),
		Columns: []Column{{Key: "sub", Header: "Sub", RowHeader: true}, {Key: "note", Header: "Note"}},
		Rows: []Row{{ID: "s1", Cells: map[string]render.HTML{
			"sub":  render.HTML(`<a id="nested-link" href="/sub/1">Sub</a>`),
			"note": render.HTML(`<span id="nested-cell">Detail</span>`),
		}}},
	}, nil)
	nestedClickable := Table(TableProps{
		Caption: "Inner clickable", RowClick: true,
		Columns: []Column{{Key: "act", Header: "Act"}, {Key: "sub", Header: "Sub", RowHeader: true}, {Key: "note", Header: "Note"}},
		Rows: []Row{{ID: "ic1", Cells: map[string]render.HTML{
			"act":  render.HTML(`<a id="ic-action" href="/ic/act">Act</a>`),
			"sub":  render.HTML(`<a id="ic-header" href="/ic/1">Inner</a>`),
			"note": render.HTML(`<span id="ic-cell">Note</span>`),
		}}},
	}, nil)
	tbl := Table(TableProps{
		Caption: "Projects", RowClick: true,
		Columns: []Column{{Key: "sub", Header: "Sub"}, {Key: "name", Header: "Name", RowHeader: true}, {Key: "status", Header: "Status"}, {Key: "act", Header: "Actions"}},
		Rows: []Row{
			{ID: "p1", Cells: map[string]render.HTML{
				"sub":    nested,
				"name":   render.HTML(`<a id="row-link" href="/projects/1">Harbor</a>`) + nestedClickable,
				"status": render.HTML(`<span id="row-cell">Active</span>`),
				"act":    render.HTML(`<button id="row-btn" type="button">Edit</button>`),
			}},
			{ID: "p2", Cells: map[string]render.HTML{
				"sub":    Table(TableProps{Caption: "Inner only", Footer: render.HTML(`<nav><a id="inner-page" href="/inner?p=2">2</a></nav>`), Columns: []Column{{Key: "k", Header: "K"}}, Rows: []Row{{Cells: map[string]render.HTML{"k": render.Text("v")}}}}, nil),
				"name":   render.Text("No link"),
				"status": render.HTML(`<span id="p2-cell">Plain</span>`),
				"act":    render.Text(""),
			}},
		},
	}, nil)
	ctx := openBehavior(t, string(tbl), BehaviorName, RowClickBehaviorName)
	mustEval(t, ctx, `window.__clicks = []; for (const id of ['row-link', 'nested-link', 'nested-page', 'inner-page', 'ic-action', 'ic-header']) document.getElementById(id).addEventListener('click', e => { e.preventDefault(); window.__clicks.push(e.currentTarget.getAttribute('href')); });`)
	mustClick(t, ctx, `#row-btn`)
	mustClick(t, ctx, `#nested-cell`)
	mustClick(t, ctx, `#p2-cell`)
	mustEval(t, ctx, `document.querySelector('#p1 caption').click()`)
	if n := evalInt(t, ctx, `window.__clicks.length`); n != 0 {
		t.Fatalf("button, nested cell, caption, or linkless outer row triggered link %d times", n)
	}
	mustClick(t, ctx, `#ic-cell`)
	mustPoll(t, ctx, `window.__clicks.length === 1 && window.__clicks[0] === '/ic/1'`, "nested clickable table row did not delegate to its own row-header link")
	mustEval(t, ctx, `window.__clicks = []`)
	mustEval(t, ctx, `document.getElementById('row-cell').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, metaKey: true}))`)
	if n := evalInt(t, ctx, `window.__clicks.length`); n != 0 {
		t.Fatalf("modified click triggered row link %d times", n)
	}
	mustClick(t, ctx, `#row-cell`)
	mustPoll(t, ctx, `window.__clicks.length === 1 && window.__clicks[0] === '/projects/1'`, "row cell click did not delegate to owning row-header link")
}

func TestE2E_DisclosureEscapeIgnoresInertBackground(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	bg := Disclosure(DisclosureProps{ID: "bg-menu", Summary: render.Text("Page menu"), Content: render.Text("Page item"), Open: true, Dismiss: true}, nil)
	fg := Disclosure(DisclosureProps{ID: "fg-menu", Summary: render.Text("Layer menu"), Content: render.Text("Layer item"), Open: true, Dismiss: true}, nil)
	ctx := openBehavior(t, `<div inert>`+string(bg)+`</div><div id="layer">`+string(fg)+`<button id="layer-btn" type="button">OK</button></div>`, DisclosureBehaviorName)
	mustEval(t, ctx, `document.getElementById('layer-btn').focus()`)
	dispatchKey(t, ctx, `#layer-btn`, "Escape")
	mustPoll(t, ctx, `!document.getElementById('fg-menu').open && document.getElementById('bg-menu').open`, "Escape closed inert background disclosure instead of only active layer disclosure")
}

func TestE2E_DisclosureTrapSharedInertWithInterceptDrawer(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test")
	}
	disc := Disclosure(DisclosureProps{
		ID:      "trap-disc",
		Summary: render.Text("Menu"),
		Content: render.HTML(`<button id="disc-btn" type="button">Action</button>`),
		Trap:    true,
	}, nil)
	body := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/rec/:id","intercept":{"from":"/","as":"drawer"}}]</script>` +
		`<div id="disc-wrap">` + string(disc) + `<a id="open-drawer" href="/rec/1">Open drawer</a></div>`
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rec/1", drawerLayer(`<div id="rec-layer"><button id="layer-close" type="button" data-cui-intercept-close>Close</button></div>`))
	}, DisclosureBehaviorName, "intercept")

	mustEval(t, ctx, `document.body.insertAdjacentHTML('afterbegin', '<header id="hdr"><button id="hdr-btn" type="button">Nav</button></header><aside id="author-inert" inert>Locked</aside>')`)
	mustClick(t, ctx, `#trap-disc > summary`)
	mustPoll(t, ctx, `document.getElementById('trap-disc').open && document.getElementById('hdr').inert && document.getElementById('author-inert').inert`, "opening trapped disclosure did not mark header inert")

	mustClick(t, ctx, `#open-drawer`)
	mustPoll(t, ctx, `!!document.getElementById('rec-layer') && document.getElementById('trap-disc').open && document.getElementById('hdr').inert && document.getElementById('disc-wrap').closest('body > *').inert`, "opening intercepted drawer while trapped disclosure is open did not keep both active and isolate background")

	mustEval(t, ctx, `document.getElementById('trap-disc').removeAttribute('open')`)
	mustPoll(t, ctx, `!document.getElementById('trap-disc').open`, "trapped disclosure did not close")
	mustPoll(t, ctx, `document.getElementById('hdr').inert && document.getElementById('author-inert').inert`, "closing trapped disclosure released header inert while intercepted drawer was still open")

	mustClick(t, ctx, `#layer-close`)
	mustPoll(t, ctx, `!document.getElementById('cui-intercept') && !document.getElementById('hdr').inert && !document.getElementById('disc-wrap').closest('body > *').inert && document.getElementById('author-inert').inert`, "closing intercepted drawer did not release shared inert while preserving author inert")
}
