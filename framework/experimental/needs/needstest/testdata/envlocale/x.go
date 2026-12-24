package envlocale

import "github.com/DonaldMurillo/gofastr/core/i18n"

func locale() i18n.Locale { return i18n.EnvLocale(nil) }
