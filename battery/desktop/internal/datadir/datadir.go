// Package datadir reads the override of the desktop battery's data directory.
package datadir

import "os"

// Env names the variable that holds the override.
const Env = "GOFASTR_DESKTOP_DATA_DIR"

// Override returns the base directory that replaces the user's config directory, or "".
func Override() string { return os.Getenv(Env) }
