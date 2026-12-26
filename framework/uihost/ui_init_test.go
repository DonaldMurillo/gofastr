package uihost

import "github.com/DonaldMurillo/gofastr/framework/ui"

func init() {
	ui.EnsureRegistered()
	ensureFullBundleRegistered()
}
