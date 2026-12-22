//go:build wasm

package framework

// The contract tools read the app's Go source, which a WebAssembly build does
// not have beside it.
func (a *App) registerContractDevTools() error { return nil }

func contractAnalyzersLinked() bool { return false }
