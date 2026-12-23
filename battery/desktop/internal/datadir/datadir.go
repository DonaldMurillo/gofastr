// Package datadir reads the directory that replaces the desktop battery's default data directory.
package datadir

import "os"

const Env = "GOFASTR_DESKTOP_DATA_DIR"

func Override() string { return os.Getenv(Env) }
