package main

import (
	"fmt"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func headlessButtonExample(icon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-btn",
		"root--primary":   "my-btn--primary",
		headless.PartIcon: "my-btn__icon",
	}
	save := headless.Button(headless.ButtonProps{
		Label:   "Save changes",
		Variant: "primary",
		Action:  html.Attrs{"data-cui-rpc": "/api/profile"},
	}, classes)
	docs := headless.Button(headless.ButtonProps{
		Label:    "Package docs",
		Href:     "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/framework/headless#Button",
		External: true,
		Icon:     icon,
	}, classes)
	return render.Join(save, docs)
}

func headlessCopyButtonExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "my-copy",
		headless.PartControl: "my-copy__btn",
		headless.PartLabel:   "my-copy__label",
		headless.PartStatus:  "sr-only",
	}
	return headless.CopyButton(headless.CopyButtonProps{
		Target:      "install-cmd",
		Label:       "Copy command",
		CopiedLabel: "Copied",
		FailedLabel: "Clipboard blocked",
		Toast:       &headless.CopyToast{Title: "Copied", Body: "go run ./cmd/gofastr dev"},
	}, classes)
}

func headlessFieldExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
		headless.PartHint:  "my-field__hint",
		headless.PartError: "my-field__error",
	}
	inputClasses := headless.Classes{headless.PartRoot: "my-input"}
	return headless.Field(headless.FieldProps{
		Label:    "Custom domain",
		For:      "custom-domain",
		Hint:     "Point a CNAME record before verifying.",
		Error:    "Must be a valid hostname without spaces.",
		Required: true,
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.Input(headless.InputProps{
			ID:          c.ID,
			Name:        "custom_domain",
			Value:       "bad domain",
			DescribedBy: c.DescribedBy,
			Invalid:     c.Invalid,
			Required:    c.Required,
		}, inputClasses)
	})
}

func headlessInputExample() render.HTML {
	classes := headless.Classes{headless.PartRoot: "my-input"}
	slug := headless.Input(headless.InputProps{
		ID:          "workspace-slug",
		Name:        "workspace_slug",
		Placeholder: "acme-ops",
		Required:    true,
		Extra:       html.Attrs{"autocomplete": "off", "minlength": "3", "maxlength": "32"},
	}, classes)
	seats := headless.Input(headless.InputProps{
		ID:        "seat-count",
		Name:      "seats",
		Type:      "number",
		Value:     "5",
		AriaLabel: "Seat count",
		Owned:     html.Attrs{"min": "1", "max": "100", "step": "1"},
	}, classes)
	return render.Join(slug, seats)
}

func headlessTextareaExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
		headless.PartHint:  "my-field__hint",
	}
	taClasses := headless.Classes{headless.PartRoot: "my-textarea"}
	notes := headless.Field(headless.FieldProps{
		Label: "Release notes",
		For:   "release-notes",
		Hint:  "Expands automatically as you add lines.",
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.Textarea(headless.TextareaProps{
			ID:          c.ID,
			Name:        "release_notes",
			Value:       "First line of notes.",
			Rows:        2,
			Autogrow:    true,
			DescribedBy: c.DescribedBy,
		}, taClasses)
	})
	payload := headless.Textarea(headless.TextareaProps{
		ID:    "webhook-payload",
		Name:  "payload",
		Value: `{"event": "invoice.paid"}`,
		Rows:  4,
		JSON:  "Enter valid JSON",
		Extra: html.Attrs{"aria-label": "Webhook payload"},
	}, taClasses)
	return render.Join(notes, payload)
}

func headlessPasswordExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
		headless.PartHint:  "my-field__hint",
	}
	pwClasses := headless.Classes{
		headless.PartRoot:        "my-password",
		headless.PartControl:     "my-password__input",
		headless.PartAffixButton: "my-password__reveal",
	}
	return headless.Field(headless.FieldProps{
		Label:    "API secret",
		For:      "api-secret",
		Hint:     "Spellcheck and autocapitalize stay off even when revealed.",
		Required: true,
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.Password(headless.PasswordProps{
			ID:          c.ID,
			Name:        "api_secret",
			Required:    c.Required,
			Invalid:     c.Invalid,
			DescribedBy: c.DescribedBy,
			Extra:       html.Attrs{"autocomplete": "new-password", "minlength": "12"},
		}, pwClasses)
	})
}

func headlessOneTimeCodeExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
		headless.PartHint:  "my-field__hint",
	}
	otpClasses := headless.Classes{
		headless.PartRoot:                 "my-otp",
		headless.PartOneTimeCodeCells:     "my-otp__cells",
		headless.PartOneTimeCodeCell:      "my-otp__cell",
		headless.PartOneTimeCodeSeparator: "my-otp__sep",
		headless.PartControl:              "my-otp__input",
	}
	return headless.Field(headless.FieldProps{
		Label:    "Verification code",
		For:      "verify-code",
		Hint:     "Enter or paste the 6-digit code from your authenticator app.",
		Required: true,
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.OneTimeCode(headless.OneTimeCodeProps{
			ID:          c.ID,
			Name:        "code",
			Digits:      6,
			GroupSize:   3,
			Placeholder: "042819",
			Required:    c.Required,
			Invalid:     c.Invalid,
			DescribedBy: c.DescribedBy,
		}, otpClasses)
	})
}

func headlessNumberInputExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:            "my-stepper",
		headless.PartLabel:           "my-stepper__label",
		headless.PartFieldRow:        "my-stepper__row",
		headless.PartControl:         "my-stepper__input",
		headless.PartNumberDecrement: "my-stepper__btn",
		headless.PartNumberIncrement: "my-stepper__btn",
		headless.PartHint:            "my-stepper__hint",
		headless.PartError:           "my-stepper__error",
	}
	min, max := 1, 10
	return headless.NumberInput(headless.NumberInputProps{
		ID:    "worker-replicas",
		Name:  "replicas",
		Label: "Worker replicas",
		Value: "3",
		Min:   &min,
		Max:   &max,
		Step:  1,
		Help:  "Clamped between 1 and 10.",
	}, classes)
}

func headlessInputGroupExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
	}
	groupClasses := headless.Classes{headless.PartRoot: "my-input-group"}
	inputClasses := headless.Classes{headless.PartRoot: "my-input-group__input"}
	return headless.Field(headless.FieldProps{
		Label: "Monthly budget (USD)",
		For:   "monthly-budget",
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.InputGroup(headless.InputGroupProps{}, groupClasses,
			html.Span(html.TextConfig{Class: "my-input-group__addon", ExtraAttrs: html.Attrs{"aria-hidden": "true"}}, render.Text("$")),
			headless.Input(headless.InputProps{
				ID:          c.ID,
				Name:        "budget",
				Type:        "number",
				Value:       "250.00",
				DescribedBy: c.DescribedBy,
				Owned:       html.Attrs{"min": "0", "step": "0.01"},
			}, inputClasses),
			html.Span(html.TextConfig{Class: "my-input-group__addon", ExtraAttrs: html.Attrs{"aria-hidden": "true"}}, render.Text("USD")),
		)
	})
}

func headlessCounterExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:             "my-counter",
		headless.PartCounterDecrement: "my-counter__btn",
		headless.PartCounterValue:     "my-counter__value",
		headless.PartCounterIncrement: "my-counter__btn",
	}
	stepper := headless.Counter(headless.CounterProps{
		Signal: "seats",
		Value:  4,
		Step:   2,
		Label:  "Seat count",
	}, classes)
	zero := 0
	display := headless.Counter(headless.CounterProps{
		Signal:      "signups",
		Value:       12483,
		AnimateFrom: &zero,
		DurationMS:  600,
		Display:     true,
	}, classes)
	return render.Join(stepper, display)
}

func headlessChoiceExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "my-choice",
		headless.PartControl: "my-choice__input",
		headless.PartText:    "my-choice__text",
		headless.PartHint:    "my-choice__hint",
	}
	checkbox := headless.Choice(headless.ChoiceProps{
		Type:    "checkbox",
		Name:    "weekly_digest",
		Value:   "1",
		Label:   "Weekly digest",
		Hint:    "Sent every Monday morning.",
		Checked: true,
		ID:      "weekly-digest",
	}, classes)
	radio := headless.Choice(headless.ChoiceProps{
		Type:  "radio",
		Name:  "restart_policy",
		Value: "always",
		Label: "Always restart",
		ID:    "restart-always",
	}, classes)
	return render.Join(checkbox, radio)
}

func headlessGroupExample() render.HTML {
	groupClasses := headless.Classes{
		headless.PartRoot:  "my-group",
		headless.PartLabel: "my-group__legend",
	}
	choiceClasses := headless.Classes{
		headless.PartRoot:    "my-choice",
		headless.PartControl: "my-choice__input",
		headless.PartText:    "my-choice__text",
	}
	return headless.Group(headless.GroupProps{
		Legend:   "Billing cycle",
		Required: true,
		ID:       "billing-cycle",
	}, groupClasses,
		headless.Choice(headless.ChoiceProps{
			Type:    "radio",
			Name:    "billing_cycle",
			Value:   "monthly",
			Label:   "Monthly",
			Checked: true,
			Extra:   html.Attrs{"required": ""},
		}, choiceClasses),
		headless.Choice(headless.ChoiceProps{
			Type:  "radio",
			Name:  "billing_cycle",
			Value: "annual",
			Label: "Annual",
			Extra: html.Attrs{"required": ""},
		}, choiceClasses),
	)
}

func headlessSwitchExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "my-switch",
		headless.PartControl: "my-switch__input",
		headless.PartText:    "my-switch__text",
	}
	return headless.Switch(headless.SwitchProps{
		Name:    "auto_deploy",
		Value:   "true",
		Label:   "Deploy on merge to main",
		Checked: true,
		ID:      "auto-deploy",
	}, classes)
}

func headlessSelectExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
	}
	selectClasses := headless.Classes{
		headless.PartRoot:   "my-select",
		headless.PartOption: "my-select__option",
	}
	return headless.Field(headless.FieldProps{
		Label:    "Team role",
		For:      "team-role",
		Required: true,
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.Select(headless.SelectProps{
			ID:          c.ID,
			Name:        "role",
			DescribedBy: c.DescribedBy,
			Placeholder: "Choose a role…",
			Required:    c.Required,
			Invalid:     c.Invalid,
			Options: []headless.Option{
				{Value: "viewer", Label: "Viewer"},
				{Value: "editor", Label: "Editor"},
				{Value: "admin", Label: "Administrator"},
			},
		}, selectClasses)
	})
}

func headlessMultiSelectExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:             "my-ms",
		headless.PartMultiSelectChips: "my-ms__chips",
		headless.PartSummary:          "my-ms__summary",
		headless.PartPanel:            "my-ms__panel",
		headless.PartMultiSelectGroup: "my-ms__group",
		headless.PartMultiSelectRow:   "my-ms__row",
		headless.PartControl:          "my-ms__check",
		headless.PartLabel:            "my-ms__label",
	}
	return headless.MultiSelect(headless.MultiSelectProps{
		Name:        "regions",
		Label:       "Target regions",
		Placeholder: "No regions chosen",
		Open:        true,
		Options: []headless.MultiSelectOption{
			{Value: "us-east-1", Label: "US East (Virginia)", Selected: true},
			{Value: "eu-central-1", Label: "EU Central (Frankfurt)"},
		},
	}, classes)
}

func headlessTagInputExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-tags",
		headless.PartLabel:         "my-tags__label",
		headless.PartTagInputZone:  "my-tags__zone",
		headless.PartTagInputList:  "my-tags__list",
		headless.PartTagInputTag:   "my-tags__chip",
		headless.PartDismiss:       "my-tags__remove",
		headless.PartTagInputField: "my-tags__field",
		headless.PartTagInputAdd:   "my-tags__add",
		headless.PartHint:          "my-tags__hint",
		headless.PartStatus:        "sr-only",
	}
	return headless.TagInput(headless.TagInputProps{
		Name:        "keywords",
		Label:       "Release keywords",
		Values:      []string{"ssr", "go"},
		Placeholder: "Add keyword…",
		MaxLength:   24,
		Help:        "Press Enter or comma to add; duplicates are ignored.",
	}, classes)
}

func headlessSliderExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:         "my-slider",
		headless.PartLabel:        "my-slider__label",
		headless.PartControl:      "my-slider__input",
		headless.PartSliderOutput: "my-slider__output",
		headless.PartSliderEdges:  "my-slider__edges",
		headless.PartSliderEdge:   "my-slider__edge",
	}
	return headless.Slider(headless.SliderProps{
		Name:           "concurrency",
		Label:          "Worker concurrency",
		Min:            2,
		Max:            32,
		Step:           2,
		Value:          8,
		ShowValue:      true,
		ShowEdgeLabels: true,
	}, classes)
}

func headlessRangeSliderExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-range",
		headless.PartLabel:       "my-range__label",
		headless.PartRangeOutput: "my-range__output",
		headless.PartRangeTrack:  "my-range__track",
		headless.PartRangeLow:    "my-range__thumb",
		headless.PartRangeHigh:   "my-range__thumb",
	}
	lo, hi := 85, 100
	return headless.RangeSlider(headless.RangeSliderProps{
		Name:      "latency",
		Label:     "Target latency (ms)",
		Min:       0,
		Max:       200,
		Step:      5,
		ValueLow:  &lo,
		ValueHigh: &hi,
		ShowValue: true,
	}, classes)
}

func headlessRatingExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:         "my-rating",
		headless.PartControl:      "my-rating__radio",
		headless.PartOptionChoice: "my-rating__choice",
		headless.PartIcon:         "my-rating__star",
	}
	return headless.Rating(headless.RatingProps{
		Name:  "score",
		Label: "Support experience",
		Max:   5,
		Value: 4,
	}, classes)
}

func headlessColorExample() render.HTML {
	fieldClasses := headless.Classes{
		headless.PartRoot:  "my-field",
		headless.PartLabel: "my-field__label",
	}
	colorClasses := headless.Classes{
		headless.PartRoot:        "my-color",
		headless.PartAffixSwatch: "my-color__swatch",
		headless.PartControl:     "my-color__hex",
	}
	return headless.Field(headless.FieldProps{
		Label: "Primary color",
		For:   "primary-color",
	}, fieldClasses, func(c headless.FieldControl) render.HTML {
		return headless.Color(headless.ColorProps{
			ID:          c.ID,
			Name:        "primary_color",
			Value:       "#2563EB",
			DescribedBy: c.DescribedBy,
			Required:    c.Required,
			Invalid:     c.Invalid,
		}, colorClasses)
	})
}

func headlessDatePickerExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:               "my-dp",
		headless.PartDatePickerInputs:   "my-dp__inputs",
		headless.PartDatePickerInput:    "my-dp__input",
		headless.PartDatePickerCalendar: "my-dp__cal",
		headless.PartDatePickerMonth:    "my-dp__month",
		headless.PartDatePickerHeader:   "my-dp__header",
		headless.PartDatePickerNav:      "my-dp__nav",
		headless.PartDatePickerCaption:  "my-dp__caption",
		headless.PartDatePickerGrid:     "my-dp__grid",
		headless.PartDatePickerWeekday:  "my-dp__weekday",
		headless.PartDatePickerCell:     "my-dp__cell",
		headless.PartDatePickerDay:      "my-dp__day",
		headless.PartDatePickerNote:     "my-dp__note",
		headless.PartDatePickerStatus:   "sr-only",
		headless.PartVisuallyHidden:     "sr-only",
	}
	return headless.DatePicker(headless.DatePickerProps{
		ID:     "booking",
		Label:  "Your stay",
		Range:  &headless.DateRange{StartName: "check_in", EndName: "check_out", Start: "2026-11-10", End: "2026-11-12"},
		Month:  "2026-11",
		Today:  "2026-11-02",
		Min:    "2026-11-01",
		Island: headless.Island{Endpoint: "/island/booking-month", Signal: "booking-calendar"},
		Path:   "/bookings/new",
		Days: map[string]headless.DateDay{
			"2026-11-13": {Disabled: true, Note: "Full"},
			"2026-11-19": {Note: "2 left"},
		},
	}, classes)
}

func headlessDatePickerMonthExample(month string) render.HTML {
	classes := headless.Classes{
		headless.PartDatePickerMonth:   "my-dp__month",
		headless.PartDatePickerHeader:  "my-dp__header",
		headless.PartDatePickerNav:     "my-dp__nav",
		headless.PartDatePickerCaption: "my-dp__caption",
		headless.PartDatePickerGrid:    "my-dp__grid",
		headless.PartDatePickerWeekday: "my-dp__weekday",
		headless.PartDatePickerCell:    "my-dp__cell",
		headless.PartDatePickerDay:     "my-dp__day",
		headless.PartDatePickerNote:    "my-dp__note",
		headless.PartVisuallyHidden:    "sr-only",
	}
	return headless.DatePickerMonth(headless.DatePickerProps{
		ID:     "booking",
		Label:  "Your stay",
		Range:  &headless.DateRange{StartName: "check_in", EndName: "check_out"},
		Month:  month,
		Today:  "2026-11-02",
		Min:    "2026-11-01",
		Island: headless.Island{Endpoint: "/island/booking-month", Signal: "booking-calendar"},
		Path:   "/bookings/new",
	}, classes)
}

func headlessFormExample(summary, fields, actions render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-form",
		headless.PartFormBody:    "my-form__body",
		headless.PartFormActions: "my-form__actions",
	}
	return headless.Form(headless.FormProps{
		ID:         "project-form",
		Action:     "/projects",
		Method:     "POST",
		Errors:     summary,
		Actions:    actions,
		LeaveGuard: "Discard unsaved project changes?",
		Request:    headless.Action{"data-cui-rpc": "/api/projects"},
	}, classes, fields)
}

func headlessFieldsetExample(fields ...render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:       "my-fieldset",
		headless.PartLegend:     "my-fieldset__legend",
		headless.PartGroupDesc:  "my-fieldset__desc",
		headless.PartGroupError: "my-fieldset__error",
		headless.PartFields:     "my-fieldset__fields",
	}
	return headless.Fieldset(headless.FieldsetProps{
		ID:          "workspace-section",
		Legend:      "Workspace",
		Description: "Shown in navigation and exported reports.",
	}, classes, fields...)
}

func headlessValidationSummaryExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:      "my-summary",
		headless.PartTitle:     "my-summary__title",
		headless.PartErrorList: "my-summary__list",
		headless.PartErrorItem: "my-summary__item",
		headless.PartErrorLink: "my-summary__link",
	}
	return headless.ValidationSummary(headless.ValidationSummaryProps{
		ID:    "project-errors",
		Title: "Fix the highlighted fields",
		Errors: []headless.FieldError{
			{For: "project-slug", Message: "Project slug: use lowercase letters, numbers, and hyphens"},
			{For: "seat-limit", Message: "Seat limit: must be at least 1"},
		},
	}, classes)
}

func headlessConditionalFieldExample(hostField render.HTML) render.HTML {
	classes := headless.Classes{headless.PartRoot: "my-conditional"}
	return headless.ConditionalField(headless.ConditionalFieldProps{
		ID:     "self-hosted-fields",
		When:   "deploy_target",
		Values: []string{"self", "airgap"},
	}, classes, hostField)
}

func headlessOptimisticActionExample(idleIcon, doneIcon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-action",
		"root--primary":             "my-action--primary",
		headless.PartActionIdle:     "my-action__label",
		headless.PartActionDone:     "my-action__label",
		headless.PartIcon:           "my-action__icon",
		headless.PartVisuallyHidden: "sr-only",
	}
	return headless.OptimisticAction(headless.OptimisticActionProps{
		Endpoint:     "/api/invoices/42/approve",
		Method:       "POST",
		IdleLabel:    "Approve",
		SuccessLabel: "Approved",
		IdleIcon:     idleIcon,
		DoneIcon:     doneIcon,
		Variant:      "primary",
		FailedText:   "Could not approve invoice. Try again.",
	}, classes)
}

func headlessToggleActionExample(idleIcon, doneIcon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-toggle",
		"root--secondary":           "my-toggle--secondary",
		headless.PartActionIdle:     "my-toggle__label",
		headless.PartActionDone:     "my-toggle__label",
		headless.PartIcon:           "my-toggle__icon",
		headless.PartVisuallyHidden: "sr-only",
	}
	bookmark := headless.ToggleAction(headless.ToggleActionProps{
		Endpoint:         "/api/items/42/bookmark",
		UntoggleEndpoint: "/api/items/42/unbookmark",
		IdleLabel:        "Bookmark",
		CommittedLabel:   "Bookmarked",
		IdleIcon:         idleIcon,
		DoneIcon:         doneIcon,
		Variant:          "secondary",
	}, classes)
	pro := headless.ToggleAction(headless.ToggleActionProps{
		Endpoint:       "/api/plan/pro",
		IdleLabel:      "Pro plan",
		CommittedLabel: "Pro plan (active)",
		Group:          "billing-plan",
		Committed:      true,
		Variant:        "secondary",
	}, classes)
	return render.Join(bookmark, pro)
}

func headlessSelectionExample(body, bar render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-selection",
		headless.PartBody:          "my-selection__body",
		headless.PartActions:       "my-selection__bar",
		headless.PartStatus:        "my-selection__count",
		headless.PartControl:       "my-selection__clear",
		headless.PartSelectionCopy: "my-selection__copy",
	}
	return headless.Selection(headless.SelectionProps{
		ID:        "team-selection",
		Form:      "invite-form",
		Floating:  true,
		CustomBar: true,
		Signal:    "selected-reviewers",
		Body:      body,
		Bar:       bar,
	}, classes)
}

func headlessSelectionItemExample(avatar render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "avatar-pick",
		headless.PartControl: "sr-only",
		headless.PartBody:    "avatar-pick__visual",
	}
	return headless.SelectionItem(headless.SelectionItemProps{
		ID:      "pick-ada",
		Name:    "reviewer",
		Value:   "ada",
		Form:    "invite-form",
		Label:   "Select Ada Lovelace",
		Content: avatar,
	}, classes)
}

func headlessToolbarExample(searchInput, sortBtn, createBtn render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:                   "my-toolbar",
		headless.PartToolbarGroup:           "my-toolbar__group",
		headless.PartToolbarLabel:           "my-toolbar__label",
		headless.PartToolbarSpacer:          "my-toolbar__spacer",
		headless.PartToolbarSearch:          "my-toolbar__search",
		headless.PartToolbarOverflow:        "my-toolbar__overflow",
		headless.PartToolbarOverflowTrigger: "my-toolbar__overflow-trigger",
		headless.PartToolbarOverflowPanel:   "my-toolbar__overflow-panel",
	}
	return headless.Toolbar(headless.ToolbarProps{
		ID:         "records-toolbar",
		Overflow:   true,
		ExtraAttrs: html.Attrs{"role": "group", "aria-label": "Record actions"},
	}, classes,
		headless.ToolbarSearch(headless.ToolbarSearchProps{
			Island: headless.Island{Endpoint: "/island/records", Signal: "records"},
		}, classes, searchInput),
		headless.ToolbarGroup(classes, "Sort", sortBtn),
		headless.ToolbarSpacer(classes),
		render.Tag("div", headless.ToolbarPinHooks(), createBtn),
	)
}

func headlessToolbarGroupExample(nameBtn, dateBtn render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartToolbarGroup: "my-toolbar__group",
		headless.PartToolbarLabel: "my-toolbar__label",
	}
	return headless.ToolbarGroup(classes, "Sort", nameBtn, dateBtn)
}

func headlessToolbarSpacerExample(left, right render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-toolbar",
		headless.PartToolbarSpacer: "my-toolbar__spacer",
	}
	return headless.Toolbar(headless.ToolbarProps{}, classes, left, headless.ToolbarSpacer(classes), right)
}

func headlessToolbarSearchExample(input render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartToolbarSearch: "my-toolbar__search",
	}
	return headless.ToolbarSearch(headless.ToolbarSearchProps{
		Island: headless.Island{Endpoint: "/island/records", Signal: "records"},
	}, classes, input)
}

func headlessRepeaterExample(rows []headless.RepeaterItem) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-repeater",
		headless.PartLabel:          "my-repeater__label",
		headless.PartRepeaterItems:  "my-repeater__items",
		headless.PartRepeaterItem:   "my-repeater__item",
		headless.PartRepeaterFields: "my-repeater__fields",
		headless.PartActions:        "my-repeater__actions",
		headless.PartDismiss:        "my-repeater__remove",
		headless.PartRepeaterAdd:    "my-repeater__add",
		headless.PartStatus:         "sr-only",
	}
	return headless.Repeater(headless.RepeaterProps{
		ID:          "headers",
		Name:        "headers",
		Label:       "Webhook headers",
		Items:       rows,
		MinItems:    1,
		MaxItems:    4,
		AddLabel:    "Add header",
		RemoveLabel: "Remove",
		Action:      "/island/headers",
		Island:      headless.Island{Endpoint: "/island/headers", Signal: "headers-items"},
	}, classes)
}

func headlessRepeaterCustomPlacementExample(values []string) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-repeater",
		headless.PartRepeaterItems:  "my-repeater__items",
		headless.PartRepeaterItem:   "my-repeater__item",
		headless.PartRepeaterFields: "my-repeater__fields",
		headless.PartStatus:         "sr-only",
	}
	items := make([]headless.RepeaterItem, len(values))
	for i, v := range values {
		items[i] = headless.RepeaterItem{
			Fields: []render.HTML{
				headless.Input(headless.InputProps{
					Name:      fmt.Sprintf("targets[%d]", i),
					Value:     v,
					AriaLabel: fmt.Sprintf("Target %d", i+1),
				}, headless.Classes{headless.PartControl: "my-input"}),
				headless.RepeaterRemove(headless.RepeaterRemoveProps{
					Name:      "targets",
					Index:     i,
					AriaLabel: fmt.Sprintf("Remove target %d", i+1),
					Disabled:  len(values) <= 1,
				}, headless.Classes{headless.PartRoot: "my-icon-btn"}, render.Text("×")),
			},
		}
	}
	header := headless.RepeaterAdd(headless.RepeaterAddProps{
		Name:     "targets",
		Disabled: len(values) >= 4,
	}, headless.Classes{headless.PartRoot: "my-add-btn"}, render.Text("+ Add target"))
	return headless.Repeater(headless.RepeaterProps{
		ID:         "targets",
		Name:       "targets",
		Items:      items,
		MinItems:   1,
		MaxItems:   4,
		Header:     header,
		HideAdd:    true,
		HideRemove: true,
	}, classes)
}

func headlessFileUploadExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:      "my-upload",
		headless.PartDropZone:  "my-upload__zone",
		headless.PartText:      "my-upload__label",
		headless.PartDropCTA:   "my-upload__cta",
		headless.PartDropHint:  "my-upload__hint",
		headless.PartDropInput: "sr-only",
		headless.PartDropList:  "my-upload__list",
		headless.PartStatus:    "my-upload__status",
	}
	return headless.FileUpload(headless.FileUploadProps{
		ID:       "release-logs",
		Name:     "attachments",
		Label:    "Attach build logs",
		CTA:      "Drop files here or click to browse",
		Hint:     ".log, .txt, or .json · Max 5 MB",
		Accept:   ".log,.txt,.json",
		Multiple: true,
	}, classes)
}

func headlessFileTriggerExample() render.HTML {
	return render.Tag("div", html.Attrs{"class": "my-trigger-row"},
		headless.FileTrigger(headless.FileTriggerProps{
			For:   "candidate-cv",
			Label: "Add CV",
		}, headless.Classes{headless.PartRoot: "my-btn"}),
		headless.Input(headless.InputProps{
			ID:    "candidate-cv",
			Name:  "cv",
			Type:  "file",
			Extra: html.Attrs{"accept": ".pdf,.docx"},
		}, headless.Classes{headless.PartRoot: "sr-only"}),
	)
}

func headlessFileUploadCustomSurfaceExample() render.HTML {
	root := headless.LimitDrop(headless.DropHooks("custom-media", nil), 10, nil)
	root = headless.QueueDrop(root, headless.DropQueueOptions{
		Append: true, MaxFiles: 4, MaxTotalMB: 20, Paste: true, Removable: true,
	}, nil)
	root = headless.TransferDrop(root, headless.DropTransferOptions{
		Mode: "chunked", URL: demoUploadChunkedPath, ValueName: "media_keys",
	}, nil)
	root["class"] = "my-custom-uploader"
	return render.Tag("div", root,
		headless.FileTrigger(headless.FileTriggerProps{For: "custom-media", Label: "Choose files"}, headless.Classes{headless.PartRoot: "my-btn"}),
		headless.Input(headless.InputProps{ID: "custom-media", Name: "media", Type: "file", Extra: html.Attrs{"accept": "image/*,.pdf", "multiple": ""}}, headless.Classes{headless.PartRoot: "sr-only"}),
		render.Tag("div", headless.DropPreviewHooks("custom-media", "cover", demoUploadCoverImgPath)),
		render.Tag("ul", headless.DropListHooks()),
		render.Tag("progress", headless.DropProgressHooks()),
		render.Tag("span", headless.DropProgressTextHooks()),
		render.Tag("button", headless.DropStartHooks(), render.Text("Upload")),
		render.Tag("button", headless.DropPauseHooks(), render.Text("Pause")),
		render.Tag("button", headless.DropCancelHooks(), render.Text("Cancel")),
		render.Tag("button", headless.DropRetryHooks(), render.Text("Retry")),
		render.Tag("button", headless.DropClearHooks(), render.Text("Remove")),
		render.Tag("div", headless.DropValuesHooks()),
		render.Tag("span", headless.DropStatusHooks()),
	)
}

func headlessStepWizardExample(planField render.HTML, summary render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:     "my-wizard",
		headless.PartSteps:    "my-wizard__rail",
		headless.PartStep:     "my-wizard__step",
		headless.PartMarker:   "sr-only",
		headless.PartStepText: "sr-only",
		headless.PartTitle:    "my-wizard__heading",
		headless.PartDesc:     "my-wizard__desc",
		headless.PartBody:     "my-wizard__fields",
		headless.PartActions:  "my-wizard__actions",
		headless.PartPrev:     "my-wizard__back",
		headless.PartNext:     "my-wizard__next",
		headless.PartStatus:   "sr-only",
	}
	return headless.StepWizard(headless.StepWizardProps{
		ID:      "setup-wizard",
		Action:  "/setup",
		Method:  "POST",
		Current: 1,
		Errors:  summary,
		HiddenFields: []render.HTML{
			render.VoidTag("input", html.Attrs{"type": "hidden", "name": "plan", "value": "team"}),
		},
		Steps: []headless.WizardStep{
			{Heading: "Plan"},
			{Heading: "Workspace", Description: "Choose a workspace slug.", Fields: []render.HTML{planField}},
			{Heading: "Confirm"},
		},
	}, classes)
}

func headlessStepsExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:     "my-steps",
		headless.PartStep:     "my-steps__item",
		headless.PartStepRow:  "my-steps__row",
		headless.PartMarker:   "my-steps__marker",
		headless.PartStepText: "my-steps__text",
		headless.PartLabel:    "my-steps__label",
		headless.PartStepHint: "my-steps__hint",
	}
	return headless.Steps(headless.StepsProps{
		Current: 3,
		Steps: []headless.Step{
			{Label: "Build artifact", Hint: "Completed in 42s", Href: "/releases/1?stage=build"},
			{Label: "Staging checks", Hint: "Smoke suite passed", Href: "/releases/1?stage=staging"},
			{Label: "Production canary", Hint: "10% traffic"},
			{Label: "Full rollout", Hint: "Pending approval"},
		},
	}, classes)
}

func headlessContainerExample(content render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-container",
		"root--size-sm":   "my-container--sm",
		"root--size-lg":   "my-container--lg",
	}
	return headless.Container(headless.ContainerProps{
		Size: "sm",
		Tag:  "section",
	}, classes, content)
}

func headlessStackExample(a, b render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:   "my-stack",
		"root--gap-lg":      "my-stack--gap-lg",
		"root--align-start": "my-stack--align-start",
	}
	return headless.Stack(headless.StackProps{
		Gap:   "lg",
		Align: "start",
	}, classes, a, b)
}

func headlessClusterExample(a, b, c render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:       "my-cluster",
		"root--gap-sm":          "my-cluster--gap-sm",
		"root--justify-between": "my-cluster--between",
	}
	return headless.Cluster(headless.ClusterProps{
		Gap:     "sm",
		Justify: "between",
	}, classes, a, b, c)
}

func headlessGridExample(items ...render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-grid",
		"root--min-md":    "my-grid--min-md",
		"root--gap-lg":    "my-grid--gap-lg",
	}
	return headless.Grid(headless.GridProps{
		Min: "md",
		Gap: "lg",
	}, classes, items...)
}

func headlessResizableExample(primary, secondary render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:               "my-resizable",
		headless.PartResizableBar:       "my-resizable__bar",
		headless.PartResizablePreset:    "my-resizable__preset",
		headless.PartResizableSize:      "my-resizable__size",
		headless.PartResizableStage:     "my-resizable__stage",
		headless.PartResizablePane:      "my-resizable__pane",
		headless.PartResizableSecondary: "my-resizable__secondary",
		headless.PartResizableHandle:    "my-resizable__handle",
	}
	return headless.Resizable(headless.ResizableProps{
		Min:           160,
		MinSecondary:  160,
		Secondary:     secondary,
		HandleContent: render.Text("⋮"),
		ShowSize:      true,
		Presets: []headless.ResizablePreset{
			{Label: "320px", Width: 320},
			{Label: "540px", Width: 540},
			{Width: 0},
		},
	}, classes, primary)
}

func headlessFullscreenExample(workspace render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:                "my-fs",
		headless.PartFullscreenBar:       "my-fs__bar",
		headless.PartFullscreenTrigger:   "my-fs__trigger",
		headless.PartFullscreenSlot:      "my-fs__slot",
		headless.PartFullscreenContent:   "my-fs__content",
		headless.PartFullscreenDialog:    "my-fs__dialog",
		headless.PartFullscreenDialogBar: "my-fs__dialog-bar",
		headless.PartFullscreenTitle:     "my-fs__title",
		headless.PartFullscreenClose:     "my-fs__close",
		headless.PartFullscreenBody:      "my-fs__body",
	}
	return headless.Fullscreen(headless.FullscreenProps{
		Title: "Live workspace",
	}, classes, workspace)
}

func headlessOverlayExample(body render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-overlay",
		headless.PartOverlayTrigger: "my-overlay__trigger",
		headless.PartOverlayDialog:  "my-overlay__dialog",
		headless.PartOverlayPanel:   "my-overlay__panel",
		headless.PartOverlayHandle:  "my-overlay__handle",
		headless.PartOverlayHeader:  "my-overlay__header",
		headless.PartOverlayTitle:   "my-overlay__title",
		headless.PartOverlayClose:   "my-overlay__close",
		headless.PartOverlayBody:    "my-overlay__body",
	}
	return headless.Overlay(headless.OverlayProps{
		ID:           "release-drawer",
		Placement:    headless.OverlayEnd,
		Title:        "Release details",
		TriggerLabel: "Inspect release",
	}, classes, body)
}

func headlessSectionExample(body, action render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-section",
		headless.PartSectionHead: "my-section__head",
		headless.PartHeader:      "my-section__heading-group",
		headless.PartSectionBrow: "my-section__eyebrow",
		headless.PartTitle:       "my-section__title",
		headless.PartDesc:        "my-section__desc",
		headless.PartFooter:      "my-section__actions",
		headless.PartSectionBody: "my-section__body",
	}
	return headless.Section(headless.SectionProps{
		ID:          "webhooks",
		Eyebrow:     "Integrations",
		Title:       "Outbound webhooks",
		Description: "Deliver signed event payloads to your endpoint.",
		Actions:     action,
	}, classes, body)
}

func headlessDividerExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-divider",
		headless.PartDividerLine: "my-divider__line",
		headless.PartText:        "my-divider__label",
		"root--orient-vertical":  "my-divider--vertical",
	}
	return render.Join(
		headless.Divider(headless.DividerProps{Label: "Or"}, classes),
		headless.Divider(headless.DividerProps{Vertical: true}, classes),
	)
}

func headlessSpacerExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-spacer",
		"root--leader":    "my-spacer--leader",
		"root--min-sm":    "my-spacer--min-sm",
	}
	return headless.Spacer(headless.SpacerProps{
		Grow:   1,
		Min:    "sm",
		Leader: true,
	}, classes)
}

func headlessCardExample(badge, footer, body render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-card",
		headless.PartCardHeader:    "my-card__header",
		headless.PartTitle:         "my-card__title",
		headless.PartCardTitleLink: "my-card__title-link",
		headless.PartDesc:          "my-card__desc",
		headless.PartCardAction:    "my-card__action",
		headless.PartCardBody:      "my-card__body",
		headless.PartFooter:        "my-card__footer",
	}
	return headless.Card(headless.CardProps{
		ID:        "release-card",
		Title:     "Release v2.4",
		TitleHref: "/releases/2-4",
		Desc:      "Stretched title link keeps footer actions independently focusable.",
		Action:    badge,
		Footer:    footer,
		Article:   true,
	}, classes, body)
}

func headlessPageHeaderExample(badge, actions render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:         "my-page-header",
		headless.PartPageText:     "my-page-header__text",
		headless.PartPageEyebrow:  "my-page-header__eyebrow",
		headless.PartPageTitleRow: "my-page-header__title-row",
		headless.PartTitle:        "my-page-header__title",
		headless.PartPageSubtitle: "my-page-header__subtitle",
		headless.PartPageActions:  "my-page-header__actions",
	}
	return headless.PageHeader(headless.PageHeaderProps{
		Eyebrow:  "Workspaces",
		Title:    "Backup policy",
		Level:    2,
		Subtitle: "Applies to every production cluster.",
		Badge:    badge,
		Actions:  actions,
	}, classes)
}

func headlessPaneHostExample(primary, secondary, tertiary render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-panehost",
		headless.PartPane: "my-panehost__pane",
		"pane--primary":   "my-panehost__pane--primary",
		"pane--secondary": "my-panehost__pane--secondary",
		"pane--tertiary":  "my-panehost__pane--tertiary",
	}
	return headless.PaneHost(headless.PaneHostProps{
		ID:             "workspace-panes",
		Primary:        primary,
		Secondary:      secondary,
		Tertiary:       tertiary,
		SecondaryOpen:  true,
		SecondaryLabel: "Inspector",
		TertiaryLabel:  "Activity",
		DeepLinkParam:  "pane",
	}, classes)
}

func headlessBreadcrumbsExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:                "my-crumbs",
		headless.PartBreadcrumbList:      "my-crumbs__list",
		headless.PartBreadcrumbItem:      "my-crumbs__item",
		headless.PartBreadcrumbLink:      "my-crumbs__link",
		headless.PartBreadcrumbSeparator: "my-crumbs__sep",
	}
	return headless.Breadcrumbs(headless.BreadcrumbsProps{
		Label: "Invoice location",
		Items: []headless.Breadcrumb{
			{Text: "Home", Href: "/"},
			{Text: "Invoices", Href: "/invoices"},
			{Text: "INV-2026-041", Current: true},
		},
	}, classes)
}

func headlessTabsExample(overview, limits render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:      "my-tabs",
		headless.PartTabsNav:   "my-tabs__nav",
		headless.PartTab:       "my-tabs__tab",
		headless.PartTabsPanel: "my-tabs__panels",
		headless.PartTabPanel:  "my-tabs__panel",
	}
	return headless.Tabs(headless.TabsProps{
		ID:           "service-tabs",
		Name:         "service_tab",
		Active:       0,
		StateAttrs:   true,
		VacateHidden: true,
		Tabs: []headless.Tab{
			{Label: "Overview", Panel: overview},
			{Label: "Limits", Panel: limits},
		},
	}, classes)
}

func headlessTreeExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:       "my-tree",
		headless.PartTreeItem:   "my-tree__item",
		headless.PartTreeRow:    "my-tree__row",
		headless.PartTreeToggle: "my-tree__toggle",
		headless.PartTreeGroup:  "my-tree__group",
	}
	return headless.Tree(headless.TreeProps{
		ID:    "repo-tree",
		Label: "Project files",
		Nodes: []headless.TreeNode{
			{
				ID:       "src",
				Label:    "src",
				Expanded: true,
				Children: []headless.TreeNode{
					{ID: "main-go", Label: "main.go", Href: "/files/main.go", Selected: true},
					{ID: "routes-go", Label: "routes.go", Href: "/files/routes.go"},
				},
			},
			{ID: "readme", Label: "README.md", Href: "/files/README.md"},
		},
	}, classes)
}

func headlessRailExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-rail",
		headless.PartRailList:    "my-rail__list",
		headless.PartRailItem:    "my-rail__item",
		headless.PartRailLink:    "my-rail__link",
		headless.PartRailEyebrow: "my-rail__eyebrow",
		headless.PartRailCount:   "my-rail__count",
	}
	return headless.Rail(headless.RailProps{
		ID:              "release-rail",
		Label:           "Release checklist",
		ObserveSelector: "#release-sections",
		TargetSelector:  "section[id]",
		Items: []headless.RailItem{
			{Eyebrow: "01", Text: "Schema", Anchor: "schema", Count: "3"},
			{Eyebrow: "02", Text: "Deploy", Anchor: "deploy", Count: "2"},
		},
	}, classes)
}

func headlessTableOfContentsExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "my-toc",
		headless.PartTOCList: "my-toc__list",
		headless.PartTOCItem: "my-toc__item",
		"toc-item--h3":       "my-toc__item--nested",
		headless.PartTOCLink: "my-toc__link",
	}
	return headless.TableOfContents(headless.TableOfContentsProps{
		ID:             "article-toc",
		Label:          "On this page",
		TargetSelector: "article",
		Items: []headless.TOCItem{
			{ID: "overview", Label: "Overview", Level: 2},
			{ID: "config", Label: "Configuration", Level: 3},
		},
	}, classes)
}

func headlessSidebarExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:               "my-sidebar",
		headless.PartSidebarDrawer:      "my-sidebar__drawer-btn",
		headless.PartSidebarInline:      "my-sidebar__inline",
		headless.PartSidebarNav:         "my-sidebar__nav",
		headless.PartSidebarItem:        "my-sidebar__item",
		headless.PartSidebarGroup:       "my-sidebar__group",
		headless.PartSidebarGroupToggle: "my-sidebar__group-toggle",
		headless.PartSidebarGroupList:   "my-sidebar__group-list",
		headless.PartSidebarToggle:      "my-sidebar__collapse",
	}
	return headless.Sidebar(headless.SidebarProps{
		ID:                 "app-sidebar",
		NavLabel:           "Workspace navigation",
		Variant:            "collapsible",
		Collapse:           "auto",
		CollapseStorageKey: "app.sidebar.collapsed",
		DrawerName:         "app-nav-drawer",
		Items: []headless.SidebarItem{
			{Label: "Overview", Href: "/", Active: true},
			{
				Label: "Operations",
				Open:  true,
				Children: []headless.SidebarItem{
					{Label: "Deploys", Href: "/deploys", MatchPrefix: "/deploys"},
					{Label: "Logs", Href: "/logs"},
				},
			},
		},
	}, classes)
}

func headlessSidebarRegionExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-sidebar-region",
		headless.PartSidebarNav:  "my-sidebar__nav",
		headless.PartSidebarItem: "my-sidebar__item",
	}
	return headless.SidebarRegion(headless.SidebarProps{
		NavLabel: "Drawer navigation",
		Items: []headless.SidebarItem{
			{Label: "Overview", Href: "/", Active: true},
			{Label: "Settings", Href: "/settings"},
		},
	}, classes)
}

func headlessSidebarDrawerTriggerExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-sidebar-trigger",
	}
	return headless.SidebarDrawerTrigger(headless.SidebarProps{
		DrawerName:  "app-nav-drawer",
		DrawerLabel: "Open workspace navigation",
	}, classes)
}

func headlessBackToTopExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:  "my-back-to-top",
		headless.PartIcon:  "my-back-to-top__icon",
		headless.PartLabel: "sr-only",
	}
	return headless.BackToTop(headless.BackToTopProps{
		Href:      "#main-content",
		Target:    "main-content",
		Label:     "Back to top",
		Threshold: 360,
		Smooth:    true,
	}, classes)
}

func headlessMenuExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-menu",
		headless.PartSummary:     "my-menu__trigger",
		headless.PartPanel:       "my-menu__panel",
		headless.PartMenuItem:    "my-menu__item",
		headless.PartMenuSubmenu: "my-menu__submenu",
		headless.PartMenuCaret:   "my-menu__caret",
	}
	return headless.Menu(headless.MenuProps{
		ID:       "invoice-menu",
		Label:    "Invoice actions",
		Position: "bottom-end",
		Items: []headless.MenuItem{
			{Label: "View details", Href: "/invoices/42"},
			{Label: "Copy ID", Copy: &headless.MenuCopy{Target: "invoice-id", Toast: "Copied"}},
			{Label: "Density", Children: []headless.MenuItem{
				{Label: "Comfortable", Radio: "density", Checked: true},
				{Label: "Compact", Radio: "density"},
			}},
			{Separator: true},
			{Label: "Archive", RPC: "/api/invoices/42/archive", Danger: true},
		},
	}, classes)
}

func headlessDisclosureExample(body render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "my-disclosure",
		headless.PartSummary: "my-disclosure__summary",
		headless.PartPanel:   "my-disclosure__panel",
	}
	return headless.Disclosure(headless.DisclosureProps{
		ID:      "advanced-settings",
		Name:    "settings-accordion",
		Summary: render.Text("Advanced network settings"),
		Content: body,
		Open:    true,
		Dismiss: true,
	}, classes)
}

func headlessTooltipExample(trigger render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:       "my-tooltip",
		headless.PartTooltipPop: "my-tooltip__pop",
	}
	return headless.Tooltip(headless.TooltipProps{
		ID:        "copy-hint",
		Text:      "Copy share link",
		Placement: "top",
		Trigger:   trigger,
	}, classes)
}

func headlessAlertExample(icon, actions render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:     "my-alert",
		"root--danger":        "my-alert--danger",
		headless.PartHeader:   "my-alert__header",
		headless.PartIcon:     "my-alert__icon",
		headless.PartToneWord: "sr-only",
		headless.PartTitle:    "my-alert__title",
		headless.PartDesc:     "my-alert__desc",
		headless.PartBody:     "my-alert__body",
		headless.PartFooter:   "my-alert__footer",
		headless.PartDismiss:  "my-alert__dismiss",
	}
	return headless.Alert(headless.AlertProps{
		ID:           "deploy-failed",
		Tone:         "danger",
		ToneWord:     "Error",
		Title:        "Deploy failed",
		Text:         "Build exited 1 during migration verification.",
		Icon:         icon,
		Actions:      actions,
		Live:         headless.LiveAssertive,
		DismissHref:  "/deploys?dismiss=42",
		DismissLabel: "Dismiss deploy failure",
		Island:       headless.Island{Endpoint: "/islands/alerts", Signal: "alerts"},
	}, classes)
}

func headlessSystemBannerExample(action render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-sys-banner",
		"root--warning":             "my-sys-banner--warning",
		headless.PartTitle:          "my-sys-banner__title",
		headless.PartText:           "my-sys-banner__text",
		headless.PartActions:        "my-sys-banner__actions",
		headless.PartDismiss:        "my-sys-banner__dismiss",
		headless.PartVisuallyHidden: "sr-only",
	}
	noDismiss := false
	return render.Join(
		headless.SystemBanner(headless.SystemBannerProps{
			ID:     "maint-2026-12",
			Tone:   "warning",
			Shown:  true,
			Title:  "Scheduled maintenance",
			Text:   "Failover drill runs Sunday at 02:00 UTC.",
			Action: action,
		}, classes),
		headless.SystemBanner(headless.SystemBannerProps{
			ID:      "offline",
			Tone:    "warning",
			Offline: true,
			Dismiss: &noDismiss,
			Title:   "Connection lost",
			Text:    "Live updates pause until the connection recovers.",
		}, classes),
	)
}

func headlessToastExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-toast",
		"root--success":            "my-toast--success",
		headless.PartToastToneWord: "sr-only",
		headless.PartIcon:          "my-toast__icon",
		headless.PartTitle:         "my-toast__title",
		headless.PartBody:          "my-toast__body",
		headless.PartDismiss:       "my-toast__dismiss",
	}
	return headless.Toast(headless.ToastProps{
		Tone:        "success",
		Icon:        render.Text("✓"),
		Title:       "Settings saved",
		Body:        "Changes apply to new sessions immediately.",
		TTLMS:       4000,
		DismissHref: "/notifications?dismiss=1",
		Island:      headless.Island{Endpoint: "/islands/toasts", Signal: "toasts"},
	}, classes)
}

func headlessToastStackExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-toast-stack",
	}
	return headless.ToastStack(headless.ToastStackProps{
		ID:    "app-toasts",
		Label: "Notifications",
		Max:   4,
		Toasts: []render.HTML{
			headlessToastExample(),
		},
	}, classes)
}

func headlessToastTemplateExample() render.HTML {
	classes := headless.Classes{
		headless.PartToastItem:     "my-toast-item",
		headless.PartRoot:          "my-toast",
		"root--info":               "my-toast--info",
		"root--success":            "my-toast--success",
		"root--warning":            "my-toast--warning",
		"root--danger":             "my-toast--danger",
		"root--neutral":            "my-toast--neutral",
		headless.PartToastToneWord: "sr-only",
		headless.PartIcon:          "my-toast__icon",
		headless.PartTitle:         "my-toast__title",
		headless.PartBody:          "my-toast__body",
		headless.PartToastAction:   "my-toast__action",
		headless.PartDismiss:       "my-toast__dismiss",
	}
	return headless.ToastTemplate(headless.ToastTemplateProps{
		StyleName: "my-toast",
		Variants:  []string{"neutral"},
		Glyphs: map[string]string{
			"info":    "i",
			"success": "✓",
			"warning": "!",
			"danger":  "✕",
			"neutral": "•",
		},
	}, classes)
}

func headlessNotificationBellExample(icon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:   "my-bell",
		headless.PartIcon:   "my-bell__icon",
		headless.PartMarker: "my-bell__badge",
		headless.PartText:   "my-bell__count",
	}
	return headless.NotificationBell(headless.NotificationBellProps{
		ID:          "inbox-bell",
		Href:        "/notifications",
		Label:       "Inbox",
		UnreadCount: 3,
		UnreadBind:  &headless.Bind{Signal: "inbox_unread"},
		Opens:       "inbox-popover",
		Icon:        icon,
	}, classes)
}

func headlessProgressExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:          "my-progress",
		headless.PartLabel:         "my-progress__label",
		headless.PartProgressValue: "my-progress__bar",
		headless.PartDesc:          "my-progress__desc",
	}
	return render.Join(
		headless.Progress(headless.ProgressProps{
			ID:           "media-upload",
			Value:        48,
			Max:          120,
			Label:        "Media upload",
			LabelVisible: true,
			Description:  "48 of 120 files uploaded",
		}, classes),
		headless.Progress(headless.ProgressProps{
			Value: -1,
			Label: "Rebuilding search index",
		}, classes),
	)
}

func headlessSpinnerExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-spinner",
		"root--size-sm":             "my-spinner--sm",
		"root--dots":                "my-spinner--dots",
		headless.PartSpinnerRing:    "my-spinner__ring",
		headless.PartSpinnerDots:    "my-spinner__dots",
		headless.PartSpinnerDot:     "my-spinner__dot",
		headless.PartVisuallyHidden: "sr-only",
	}
	return render.Join(
		headless.Spinner(headless.SpinnerProps{
			Label:    "Syncing workspace records",
			Announce: true,
			Size:     "sm",
		}, classes),
		headless.Spinner(headless.SpinnerProps{
			Label:   "Saving changes",
			Variant: "dots",
		}, classes),
	)
}

func headlessSkeletonExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-skeleton",
		headless.PartSkeleton:       "my-skeleton__line",
		"skeleton-line--text":       "my-skeleton__line--text",
		headless.PartVisuallyHidden: "sr-only",
	}
	return headless.Skeleton(headless.SkeletonProps{
		ID:    "loading-activity",
		Label: "Loading activity feed",
		Lines: 3,
		Shape: "text",
	}, classes)
}

func headlessEmptyStateExample(action render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:       "my-empty",
		headless.PartEmptyTitle: "my-empty__title",
		headless.PartEmptyDesc:  "my-empty__desc",
		headless.PartEmptyAct:   "my-empty__action",
	}
	return headless.EmptyState(headless.EmptyStateProps{
		ID:          "empty-webhooks",
		Title:       "No webhooks configured",
		Level:       3,
		Description: "Add an endpoint to receive delivery events when records change.",
		Action:      action,
	}, classes)
}

func headlessDetailListExample(statusBadge render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-details",
		headless.PartDetailRow:   "my-details__row",
		headless.PartDetailTerm:  "my-details__term",
		headless.PartDetailValue: "my-details__value",
	}
	return headless.DetailList(headless.DetailListProps{
		ID: "release-details",
		Rows: []headless.DetailRow{
			{Label: "Region", Value: render.Text("us-east-1")},
			{Label: "Status", Value: statusBadge},
			{Label: "Notes", Value: render.Text("—")},
		},
	}, classes)
}

func headlessBadgeExample(icon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot: "my-badge",
		headless.PartIcon: "my-badge__icon",
	}
	return headless.Badge(headless.BadgeProps{
		ID:    "status-healthy",
		Label: "Healthy",
		Icon:  icon,
	}, classes)
}

func headlessTagExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:         "my-tag",
		headless.PartLabel:        "my-tag__label",
		headless.PartBadgeDismiss: "my-tag__dismiss",
	}
	return headless.Tag(headless.TagProps{
		ID:            "filter-beta",
		Label:         "beta",
		DismissHref:   "/items?dismiss=beta",
		DismissMethod: "POST",
		Island:        headless.Island{Endpoint: "/islands/tags", Signal: "active_tags"},
	}, classes)
}

func headlessTimelineExample(icon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:         "my-timeline",
		headless.PartTimelineItem: "my-timeline__item",
		headless.PartTimelineMark: "my-timeline__mark",
		headless.PartTimelineHead: "my-timeline__head",
		headless.PartTimelineMeta: "my-timeline__meta",
		headless.PartTimelineTime: "my-timeline__time",
		headless.PartTimelineBody: "my-timeline__body",
		headless.PartTitle:        "my-timeline__title",
		headless.PartDesc:         "my-timeline__desc",
	}
	return headless.Timeline(headless.TimelineProps{
		ID:    "deploy-timeline",
		Label: "Release history",
		Events: []headless.Event{
			{
				Title:   "Production rollout completed",
				Meta:    "by mina",
				Detail:  "Serving v2.14.0 across 4 regions.",
				When:    "2m ago",
				Machine: "2026-12-13T14:32:00Z",
				Tone:    "success",
				Icon:    icon,
			},
			{
				Title:   "Canary verified",
				Detail:  "Error rate stayed below 0.02%.",
				When:    "12m ago",
				Machine: "2026-12-13T14:20:00Z",
				Tone:    "info",
			},
		},
	}, classes)
}

func headlessJSONTreeExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:      "my-json",
		headless.PartControl:   "my-json__group",
		headless.PartTitle:     "my-json__summary",
		headless.PartBody:      "my-json__list",
		headless.PartLabel:     "my-json__key",
		headless.PartText:      "my-json__entry",
		headless.PartJSONColon: "my-json__colon",
		headless.PartJSONType:  "my-json__type",
		headless.PartJSONCount: "my-json__count",
		headless.PartJSONStr:   "my-json__str",
		headless.PartJSONNum:   "my-json__num",
		headless.PartJSONBool:  "my-json__bool",
		headless.PartJSONNull:  "my-json__null",
		headless.PartJSONEmpty: "my-json__empty",
	}
	return headless.JSONTree(headless.JSONTreeProps{
		ID:        "payload-tree",
		OpenDepth: 1,
		Value: map[string]any{
			"service": "billing-api",
			"healthy": true,
			"limits":  map[string]any{"burst": 40, "perMinute": 600},
		},
	}, classes)
}

func headlessStatCardExample(icon, action render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:      "my-stat",
		headless.PartHeader:    "my-stat__header",
		headless.PartIcon:      "my-stat__icon",
		headless.PartLabel:     "my-stat__label",
		headless.PartStatLink:  "my-stat__link",
		headless.PartStatValue: "my-stat__value",
		headless.PartStatTrend: "my-stat__trend",
		"stat-trend--up":       "my-stat__trend--up",
	}
	return headless.StatCard(headless.StatCardProps{
		ID:        "stat-mrr",
		Label:     "Monthly recurring revenue",
		Value:     "$48,210",
		Trend:     "+8.4% vs last month",
		Direction: "up",
		Href:      "/billing/revenue",
		Icon:      icon,
		Action:    action,
	}, classes)
}

func headlessGalleryExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:    "my-gallery",
		headless.PartControl: "my-gallery__item",
		headless.PartHeader:  "my-gallery__figure",
		headless.PartLabel:   "my-gallery__link",
		headless.PartBody:    "my-gallery__img",
		headless.PartText:    "my-gallery__caption",
	}
	return headless.Gallery(headless.GalleryProps{
		ID:       "release-gallery",
		Label:    "Release screenshots",
		Lightbox: headless.GalleryLightbox{Name: "asset-viewer", Group: "release-shots"},
		Items: []headless.GalleryItem{
			{Src: "/flight.svg", Alt: "GoFastr flight-path banner", Caption: "Banner", Width: 600, Height: 100},
			{Src: "/__gofastr/icons/icon-512.png", Thumb: "/__gofastr/icons/icon-192.png", Alt: "GoFastr emblem", Caption: "Emblem", Width: 192, Height: 192},
		},
	}, classes)
}

func headlessLightboxViewerExample(prevIcon, nextIcon, downloadIcon render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-lightbox",
		headless.PartVisuallyHidden: "sr-only",
		headless.PartFigure:         "my-lightbox__figure",
		headless.PartViewport:       "my-lightbox__viewport",
		headless.PartImage:          "my-lightbox__image",
		headless.PartStatus:         "sr-only",
		headless.PartCaption:        "my-lightbox__caption",
		headless.PartToolbar:        "my-lightbox__toolbar",
		headless.PartPrev:           "my-lightbox__prev",
		headless.PartNext:           "my-lightbox__next",
		headless.PartDownload:       "my-lightbox__download",
	}
	return headless.LightboxViewer(headless.LightboxViewerProps{
		Name:         "asset-viewer",
		Label:        "Asset viewer",
		Nav:          true,
		Caption:      true,
		Download:     true,
		PrevIcon:     prevIcon,
		NextIcon:     nextIcon,
		DownloadIcon: downloadIcon,
	}, classes)
}

func headlessCarouselExample(first, second, third render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-carousel",
		headless.PartCarouselStage:  "my-carousel__stage",
		headless.PartCarouselTrack:  "my-carousel__track",
		headless.PartCarouselSlide:  "my-carousel__slide",
		headless.PartCarouselDot:    "my-carousel__dot",
		headless.PartCarouselPrev:   "my-carousel__prev",
		headless.PartCarouselNext:   "my-carousel__next",
		headless.PartCarouselPause:  "my-carousel__pause",
		headless.PartVisuallyHidden: "sr-only",
		headless.PartMarker:         "my-carousel__dots",
	}
	return headless.Carousel(headless.CarouselProps{
		ID:           "featured-carousel",
		Label:        "Featured highlights",
		Loop:         true,
		AutoRotateMS: 6000,
		Slides: []headless.CarouselSlide{
			{Label: "Slide 1", Content: first},
			{Label: "Slide 2", Content: second},
			{Label: "Slide 3", Content: third},
		},
	}, classes)
}

func headlessFieldRowExample(firstName, lastName render.HTML) render.HTML {
	classes := headless.Classes{
		headless.PartFieldRow: "my-field-row",
	}
	return headless.FieldRow(classes, firstName, lastName)
}

func headlessComboboxExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:            "my-combobox",
		headless.PartLabel:           "my-combobox__label",
		headless.PartComboboxForm:    "my-combobox__form",
		headless.PartComboboxInput:   "my-combobox__input",
		headless.PartComboboxListbox: "my-combobox__listbox",
		headless.PartComboboxOption:  "my-combobox__option",
		headless.PartComboboxEmpty:   "my-combobox__empty",
		headless.PartComboboxStatus:  "sr-only",
		headless.PartText:            "my-combobox__text",
		headless.PartComboboxMeta:    "my-combobox__meta",
	}
	return headless.Combobox(headless.ComboboxProps{
		ID:             "site-search",
		Name:           "q",
		Label:          "Search docs",
		Placeholder:    "Search components and guides",
		EmptyText:      "No docs matched.",
		Island:         &headless.Island{Endpoint: "/islands/search", Signal: "site_search"},
		NoScriptAction: "/search",
		DebounceMS:     200,
	}, classes)
}

func headlessComboboxRowsExample() render.HTML {
	classes := headless.Classes{
		headless.PartComboboxOption: "my-combobox__option",
		headless.PartText:           "my-combobox__text",
		headless.PartComboboxMeta:   "my-combobox__meta",
	}
	return headless.ComboboxRows("site-search-listbox", []headless.ComboboxOption{
		{ID: "opt-forms", Value: "forms", Label: "Form validation", Meta: "/docs/forms", Href: "/docs/forms"},
		{ID: "opt-table", Value: "table", Label: "DataTable", Meta: "/components/datatable", Href: "/components/datatable"},
	}, classes)
}

func headlessTableExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:        "my-table-wrap",
		headless.PartScroll:      "my-table-scroll",
		headless.PartTable:       "my-table",
		headless.PartCaption:     "sr-only",
		headless.PartHead:        "my-table__head",
		headless.PartRow:         "my-table__row",
		headless.PartSort:        "my-table__sort",
		headless.PartCell:        "my-table__cell",
		headless.PartEmpty:       "my-table__empty",
		headless.PartTableSelect: "my-table__select",
		headless.PartStatus:      "sr-only",
	}
	return headless.Table(headless.TableProps{
		ID:      "invoices-table",
		Caption: "Recent invoices",
		Path:    "/invoices",
		SortBy:  "amount",
		SortDir: headless.SortDesc,
		Columns: []headless.Column{
			{Key: "pick", SelectAll: "invoice_id"},
			{Key: "number", Header: "Invoice", RowHeader: true, Sortable: true},
			{Key: "amount", Header: "Amount", Sortable: true, Variant: "numeric"},
		},
		Rows: []headless.Row{
			{ID: "inv-1042", Cells: map[string]render.HTML{
				"pick":   render.HTML(`<input type="checkbox" name="invoice_id" value="1042" aria-label="Select INV-1042">`),
				"number": render.Text("INV-1042"),
				"amount": render.Text("$2,400.00"),
			}},
		},
	}, classes)
}

func headlessPaginationExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:           "my-pagination",
		headless.PartPagination:     "my-pagination__list",
		headless.PartPaginationLink: "my-pagination__link",
		headless.PartPaginationGap:  "my-pagination__gap",
	}
	return headless.Pagination(headless.PaginationProps{
		ID:        "invoices-pages",
		AriaLabel: "Invoice pages",
		Path:      "/invoices",
		Page:      3,
		Pages:     12,
		Window:    1,
	}, classes)
}

func headlessSortableListExample() render.HTML {
	classes := headless.Classes{
		headless.PartRoot:         "my-sortable",
		headless.PartSortableItem: "my-sortable__item",
		headless.PartSortableGrip: "my-sortable__grip",
		headless.PartLabel:        "my-sortable__label",
	}
	return headless.SortableList(headless.SortableListProps{
		ID:          "sprint-backlog",
		Label:       "Sprint priorities",
		RPCPath:     "/api/backlog/reorder",
		Version:     "v14",
		ConflictRPC: "/api/backlog/rows",
		Items: []headless.SortableItem{
			{Key: "task-1", Label: "Verify billing webhook"},
			{Key: "task-2", Label: "Ship dark-mode tokens"},
		},
	}, classes)
}

func headlessSortableItemsExample() render.HTML {
	classes := headless.Classes{
		headless.PartSortableItem: "my-sortable__item",
		headless.PartSortableGrip: "my-sortable__grip",
		headless.PartLabel:        "my-sortable__label",
	}
	return headless.SortableItems(headless.SortableListProps{
		Label: "Sprint priorities",
		Items: []headless.SortableItem{
			{Key: "task-2", Label: "Ship dark-mode tokens"},
			{Key: "task-1", Label: "Verify billing webhook"},
		},
	}, classes)
}
