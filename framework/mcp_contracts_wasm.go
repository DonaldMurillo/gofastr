//go:build wasm

package framework

// The contract tools read the app's Go source, which a WebAssembly build does
// not have beside it. Leaving the analyzers out also saves about 5 MiB.
func (a *App) registerContractDevTools() error { return nil }
