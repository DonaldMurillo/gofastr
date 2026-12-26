package headless

// builtinSpecNames lets Register detect collisions with built-in spec names
// without forcing registerBuiltinSpecs and every component into binaries that
// never call Specs or SpecOf.
var builtinSpecNames = map[string]bool{
	"Alert":                true,
	"BackToTop":            true,
	"Badge":                true,
	"Breadcrumbs":          true,
	"Button":               true,
	"Card":                 true,
	"Carousel":             true,
	"Choice":               true,
	"Cluster":              true,
	"Color":                true,
	"Combobox":             true,
	"ComboboxRows":         true,
	"ConditionalField":     true,
	"Container":            true,
	"CopyButton":           true,
	"Counter":              true,
	"DatePicker":           true,
	"DatePickerMonth":      true,
	"DetailList":           true,
	"Disclosure":           true,
	"Divider":              true,
	"EmptyState":           true,
	"Field":                true,
	"FieldRow":             true,
	"Fieldset":             true,
	"FileUpload":           true,
	"Form":                 true,
	"Fullscreen":           true,
	"Gallery":              true,
	"Grid":                 true,
	"Group":                true,
	"Input":                true,
	"InputGroup":           true,
	"JSONTree":             true,
	"LightboxViewer":       true,
	"Menu":                 true,
	"MultiSelect":          true,
	"NotificationBell":     true,
	"NumberInput":          true,
	"OneTimeCode":          true,
	"OptimisticAction":     true,
	"Overlay":              true,
	"PageHeader":           true,
	"Pagination":           true,
	"PaneHost":             true,
	"Password":             true,
	"Progress":             true,
	"Rail":                 true,
	"RangeSlider":          true,
	"Rating":               true,
	"Repeater":             true,
	"RepeaterAdd":          true,
	"RepeaterRemove":       true,
	"Resizable":            true,
	"Section":              true,
	"Select":               true,
	"Selection":            true,
	"SelectionItem":        true,
	"Sidebar":              true,
	"SidebarDrawerTrigger": true,
	"SidebarRegion":        true,
	"Skeleton":             true,
	"Slider":               true,
	"SortableItems":        true,
	"SortableList":         true,
	"Spacer":               true,
	"Spinner":              true,
	"Stack":                true,
	"StatCard":             true,
	"StepWizard":           true,
	"Steps":                true,
	"Switch":               true,
	"SystemBanner":         true,
	"Table":                true,
	"TableOfContents":      true,
	"Tabs":                 true,
	"Tag":                  true,
	"TagInput":             true,
	"Textarea":             true,
	"Timeline":             true,
	"Toast":                true,
	"ToastStack":           true,
	"ToastTemplate":        true,
	"ToggleAction":         true,
	"Toolbar":              true,
	"ToolbarGroup":         true,
	"ToolbarSearch":        true,
	"ToolbarSpacer":        true,
	"Tooltip":              true,
	"Tree":                 true,
	"ValidationSummary":    true,
}

func registerBuiltinSpecs() {
	registerSpec_action_1()
	registerSpec_breadcrumbs_1()
	registerSpec_carousel_spec_1()
	registerSpec_choice_1()
	registerSpec_collections_1()
	registerSpec_combobox_1()
	registerSpec_control_1()
	registerSpec_controls_1()
	registerSpec_copy_1()
	registerSpec_counter_1()
	registerSpec_datepicker_1()
	registerSpec_disclosure_1()
	registerSpec_feedback_1()
	registerSpec_field_1()
	registerSpec_field_2()
	registerSpec_form_1()
	registerSpec_fullscreen_1()
	registerSpec_gallery_1()
	registerSpec_jsontree_1()
	registerSpec_layout_1()
	registerSpec_layout_2()
	registerSpec_layout_3()
	registerSpec_layout_4()
	registerSpec_layout_5()
	registerSpec_layout_6()
	registerSpec_layout_7()
	registerSpec_lightbox_1()
	registerSpec_menu_1()
	registerSpec_multiselect_1()
	registerSpec_nav_1()
	registerSpec_nav_2()
	registerSpec_notification_1()
	registerSpec_otp_1()
	registerSpec_overlay_1()
	registerSpec_page_1()
	registerSpec_page_2()
	registerSpec_page_3()
	registerSpec_page_4()
	registerSpec_panehost_1()
	registerSpec_progress_1()
	registerSpec_rail_1()
	registerSpec_resizable_1()
	registerSpec_selection_1()
	registerSpec_sidebar_1()
	registerSpec_sidebar_2()
	registerSpec_sidebar_3()
	registerSpec_sortablelist_1()
	registerSpec_sortablelist_2()
	registerSpec_status_1()
	registerSpec_stepwizard_1()
	registerSpec_surface_1()
	registerSpec_system_1()
	registerSpec_table_1()
	registerSpec_tabs_1()
	registerSpec_toc_1()
	registerSpec_tooltip_1()
	registerSpec_tree_1()
	registerSpec_upload_1()
	registerSpec_validation_1()
}
