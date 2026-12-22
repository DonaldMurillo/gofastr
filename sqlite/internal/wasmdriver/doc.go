// Package wasmdriver is the database/sql driver for SQLite in an app compiled
// to WebAssembly. The host page or worker runs the official SQLite build
// beside the app (internal/wasmhost), and this driver calls it.
package wasmdriver
