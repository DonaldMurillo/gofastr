package ui

import (
	"context"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/internal/staticbanner"
)

type lazyStyle struct {
	name string
	fn   func(style.Theme) string
	load registry.LoadMode
	once sync.Once
	reg  *registry.Style
}

func (s *lazyStyle) Name() string { return s.name }

func (s *lazyStyle) registerOnly() *registry.Style {
	s.once.Do(func() {
		registry.RegisterBuiltins(func() {
			if s.load != 0 {
				s.reg = registry.RegisterStyle(s.name, s.fn, registry.WithLoad(s.load))
			} else {
				s.reg = registry.RegisterStyle(s.name, s.fn)
			}
		})
	})
	return s.reg
}

func (s *lazyStyle) ensure() *registry.Style {
	ensureCoreUI()
	return s.registerOnly()
}

func (s *lazyStyle) Entry() *registry.Entry {
	return s.ensure().Entry()
}

func (s *lazyStyle) WrapHTML(h render.HTML) render.HTML {
	return s.ensure().WrapHTML(h)
}

type lazyClasses struct {
	once sync.Once
	fn   func() headless.Classes
	val  headless.Classes
}

func (c *lazyClasses) get() headless.Classes {
	c.once.Do(func() { c.val = c.fn() })
	return c.val
}

var (
	coreUIOnce    sync.Once
	prepareUIOnce sync.Once
	builtinsOnce  sync.Once
)

func init() {
	registry.OnResolveTemplate(resolveBuiltinTemplate)
	registry.OnResolveBehavior(resolveBuiltinBehavior)
}

func resolveBuiltinTemplate(name string) bool {
	switch name {
	case preset.ConfirmTemplate, preset.ToastTemplate:
		ensureCoreUI()
	case preset.DictateButtonTemplate:
		ensureDictateRegistered()
	default:
		return false
	}
	return true
}

func resolveBuiltinBehavior(name string) bool {
	switch name {
	case "dictate", "dictate-audio", "dictate-ui":
		ensureDictateRegistered()
	case "filedropzone":
		ensureFileDropzoneBehavior()
	case "lightbox", "lightbox-zoom":
		ensureLightboxBehavior()
	case "searchinput":
		ensureSearchInputBehavior()
	default:
		return false
	}
	return true
}

// EnsureCoreRegistered registers only the ambient framework/ui resources
// (button LoadAlways sheet, toast/confirm templates, static banner renderer,
// component options compiler, and core headless behaviors) without forcing
// unused UI component stylesheets or behaviors into the binary.
func EnsureCoreRegistered() {
	ensureCoreUI()
}

func ensureCoreUI() {
	coreUIOnce.Do(func() {
		headless.EnsureCoreRegistered()
		buttonStyle.registerOnly()
		staticbanner.Render = func(ctx context.Context, title, body, dismissID string) string {
			return string(Banner(BannerConfig{
				Ctx:         ctx,
				Title:       title,
				Body:        body,
				Variant:     BannerInfo,
				Dismissible: true,
				DismissID:   dismissID,
			}))
		}
		registry.RegisterBuiltins(func() {
			_ = registry.RegisterStyle("ui-toast-stack", toastStackCSS)
			_ = registry.RegisterTemplate(preset.ConfirmTemplate, confirmDialogTemplate)
			_ = registry.RegisterTemplate(preset.ToastTemplate, toastTemplate)
		})
	})
	prepareUIOnce.Do(func() {
		registry.OnPrepare(EnsureRegistered)
	})
}

// EnsureRegistered registers all built-in framework/ui styles, templates,
// behaviors, component options, and framework/headless behaviors once.
// It is safe to call concurrently and is invoked automatically by
// ui.ComponentCSS and full-bundle tests so non-UI apps pay zero init or
// binary cost.
func EnsureRegistered() {
	builtinsOnce.Do(registerBuiltins)
}

var builtinStyles = []*lazyStyle{
	&actionListStyle,
	&anchoredRailStyle,
	&animatedCounterStyle,
	&aspectRatioStyle,
	&authCardStyle,
	&avatarGroupStyle,
	&avatarStyle,
	&backToTopStyle,
	&bannerStyle,
	&barChartStyle,
	&breadcrumbsStyle,
	&buttonStyle,
	&calloutStyle,
	&cardStyle,
	&carouselStyle,
	&changeListStyle,
	&chartEmptyStyle,
	&codeBlockStyle,
	&codeTabsStyle,
	&collapsibleStyle,
	&colorFieldStyle,
	&colorPickerStyle,
	&columnPickerStyle,
	&comboboxStyle,
	&commandPaletteStyle,
	&commandPaletteTriggerStyle,
	&commentThreadStyle,
	&conditionalFieldStyle,
	&confirmActionStyle,
	&confirmDialogStyle,
	&containerStyle,
	&contentRowStyle,
	&copyButtonStyle,
	&counterStyle,
	&dataTableStyle,
	&datePickerStyle,
	&detailListStyle,
	&diffViewerStyle,
	&dividerStyle,
	&drawerBarStyle,
	&dropdownStyle,
	&dropzoneStyle,
	&emptyStateStyle,
	&entryListStyle,
	&factBoxStyle,
	&fileUploadStyle,
	&filterChipBarStyle,
	&filterRowsStyle,
	&filterToolbarStyle,
	&formFieldStyle,
	&formFrameStyle,
	&formRepeaterStyle,
	&formSectionStyle,
	&formStyle,
	&fullscreenStyle,
	&galleryStyle,
	&gaugeStyle,
	&globalSearchStyle,
	&heatmapStyle,
	&heroSplitStyle,
	&heroStyle,
	&imageStyle,
	&inlineCodeStyle,
	&inlineEditStyle,
	&inputGroupStyle,
	&jsonViewerStyle,
	&layoutStyle,
	&lightboxStyle,
	&lineChartStyle,
	&linkStyle,
	&listDetailStyle,
	&markdownStyle,
	&menuStyle,
	&metricBandStyle,
	&multiselectStyle,
	&mutedStyle,
	&networkRetryBannerStyle,
	&notificationBellStyle,
	&notificationStyle,
	&numberInputStyle,
	&oneTimeCodeStyle,
	&optimisticActionStyle,
	&pageHeaderStyle,
	&paginationStyle,
	&paneHostStyle,
	&passwordInputStyle,
	&pickerStyle,
	&pieChartStyle,
	&pollingIndicatorStyle,
	&pricingCardStyle,
	&progressStepsStyle,
	&progressStyle,
	&rangeSliderStyle,
	&ratingDisplayStyle,
	&ratingStyle,
	&recordSummaryStyle,
	&repeaterStyle,
	&resizableStyle,
	&responsiveStyle,
	&scatterChartStyle,
	&searchInputStyle,
	&searchResultsStyle,
	&sectionStyle,
	&segmentedLinksStyle,
	&segmentedStyle,
	&selectStyle,
	&selectionStyle,
	&shortIDStyle,
	&shortcutHintStyle,
	&shortcutListStyle,
	&shortcutSheetStyle,
	&sidebarBrandStyle,
	&sidebarStyle,
	&signOutStyle,
	&signalToggleStyle,
	&skeletonPresetsStyle,
	&skipLinkStyle,
	&sliderStyle,
	&sortablelistStyle,
	&sparklineStyle,
	&spinnerStyle,
	&statCardStyle,
	&statStripStyle,
	&statusBadgeStyle,
	&statusPillStyle,
	&stepRailStyle,
	&stepWizardStyle,
	&stickyStyle,
	&tabNavStyle,
	&tabsStyle,
	&tagInputStyle,
	&tagStyle,
	&terminalBlockStyle,
	&textAreaStyle,
	&themeToggleStyle,
	&thumbnailStyle,
	&timePickerStyle,
	&timelineStyle,
	&tocStyle,
	&toggleActionStyle,
	&toggleStyle,
	&toolbarStyle,
	&tooltipStyle,
	&treeStyle,
	&validationSummaryStyle,
	&videoStyle,
	&waterfallStyle,
	&workbenchStyle,
}

func registerBuiltins() {
	ensureCoreUI()
	headless.EnsureRegistered()
	interactive.EnsureRegistered()
	for _, s := range builtinStyles {
		s.registerOnly()
	}
	ensureDictateRegistered()
	ensureFileDropzoneBehavior()
	ensureLightboxBehavior()
	ensureSearchInputBehavior()
}
