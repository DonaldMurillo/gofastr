package headless

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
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
