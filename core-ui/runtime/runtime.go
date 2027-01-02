package runtime

import (
	_ "embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/internal/gzembed"
	"github.com/DonaldMurillo/gofastr/internal/mediatype"
)

//go:generate go run ../../internal/gzembed/cmd/packembed -out assets.tar.gz colorscheme.js embed-loader.js lazy-loader.js frag/*.js src/*.js

//go:embed assets.tar.gz
var runtimeAssetsTarGZ []byte

var runtimeAssetsFS = &gzembed.TarFS{DataPtr: &runtimeAssetsTarGZ}

var (
	rpcSourceOnce      sync.Once
	rpcSourceVal       string
	envelopeSourceOnce sync.Once
	envelopeSourceVal  string
	navSourceOnce      sync.Once
	navSourceVal       string
)

func rpcSource() string {
	rpcSourceOnce.Do(func() {
		rpcSourceVal = mediatype.WithJSONResponseCheck(mustReadScript(runtimeAssetsFS, "src/rpc.js"))
	})
	return rpcSourceVal
}

func envelopeSource() string {
	envelopeSourceOnce.Do(func() {
		envelopeSourceVal = mediatype.WithHTMLResponseCheck(mustReadScript(runtimeAssetsFS, "src/envelope.js"))
	})
	return envelopeSourceVal
}

func navSource() string {
	navSourceOnce.Do(func() {
		navSourceVal = mediatype.WithHTMLResponseCheck(mustReadScript(runtimeAssetsFS, "frag/nav.js"))
	})
	return navSourceVal
}

func mustReadScript(files fs.FS, path string) string {
	raw, err := fs.ReadFile(files, path)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

var (
	bundleOnce sync.Once
	bundleData string
	bundleErr  error
)

const iifeHeader = "// GoFastr Core-UI Runtime v0.4, ES2020+ (composed: full = kernel+signals+nav+widgets-boot)\n" +
	"// Assembled by the Go composer (core-ui/runtime/runtime.go composeFull) from\n" +
	"// core-ui/runtime/frag/*.js; RuntimeJS() serves it minified.\n" +
	"(() => {\n" +
	"  'use strict';\n"

const iifeFooter = "\n})();\n"

var fullFragmentOrder = []string{"document", "kernel", "loader", "signals", "nav", "toast", "widgets-delegators", "widgets-boot", "hydrate", "boot"}

func readFragment(name string) (string, error) {
	if name == "nav" {
		return navSource(), nil
	}
	raw, err := fs.ReadFile(runtimeAssetsFS, "frag/"+name+".js")
	return string(raw), err
}

func composeFragments(header string, order []string) (string, error) {
	var b strings.Builder
	b.WriteString(header)
	for _, name := range order {
		data, err := readFragment(name)
		if err != nil {
			return "", fmt.Errorf("compose fragment %q: %w", name, err)
		}
		b.WriteByte('\n')
		b.WriteString(strings.TrimRight(data, "\n"))
		b.WriteByte('\n')
	}
	b.WriteString(iifeFooter)
	return b.String(), nil
}

func composeFull() (string, error) {
	return composeFragments(iifeHeader, fullFragmentOrder)
}

var hydrationFragmentOrder = []string{"document", "kernel", "loader", "signals", "toast", "boot-hydration", "hydrate", "boot"}

func composeHydration() (string, error) {
	return composeFragments("(() => {\n  'use strict';\n", hydrationFragmentOrder)
}

var rootFragmentOrder = []string{"root", "kernel", "loader", "signals", "hydrate", "boot-root"}

func composeRoot() (string, error) {
	return composeFragments("(() => {\n  'use strict';\n", rootFragmentOrder)
}

func cachedComposition(compose func() (string, error)) func() (string, error) {
	return sync.OnceValues(func() (string, error) {
		raw, err := compose()
		if err != nil {
			return "", err
		}
		return minify.ServedJS(raw), nil
	})
}

var hydrationJS = cachedComposition(composeHydration)
var rootJS = cachedComposition(composeRoot)

// RootJS returns the runtime for a single hydration root.
func RootJS() (string, error) { return rootJS() }

// HydrationJS returns the runtime without navigation or widget discovery.
func HydrationJS() (string, error) { return hydrationJS() }

// RuntimeJS returns the full composition with navigation and widget discovery.
func RuntimeJS() (string, error) {
	bundleOnce.Do(func() {
		raw, err := composeFull()
		if err != nil {
			bundleErr = err
			return
		}
		bundleData = minify.ServedJS(raw)
	})
	return bundleData, bundleErr
}

// MustRuntimeJS returns the bundled runtime or panics.
func MustRuntimeJS() string {
	js, err := RuntimeJS()
	if err != nil {
		panic(err)
	}
	return js
}

// RuntimeSize returns the byte size of the bundled runtime.
func RuntimeSize() int {
	js, err := RuntimeJS()
	if err != nil {
		return 0
	}
	return len(js)
}

const staticIifeHeader = "// GoFastr Core-UI Runtime v0.4, ES2020+ (composed: static = kernel+rpc-stub+signals+nav+widgets-delegators+widgets-boot-static)\n" +
	"// Assembled by the Go composer (core-ui/runtime/runtime.go composeStatic) from\n" +
	"// core-ui/runtime/frag/*.js. Served only by the static exporter\n" +
	"// (framework/static.Builder) for serverless SSG output.\n" +
	"(() => {\n" +
	"  'use strict';\n"

var staticFragmentOrder = []string{"document", "kernel", "rpc-stub", "loader", "signals", "nav", "toast", "widgets-delegators", "widgets-boot-static", "hydrate", "boot"}

func composeStatic() (string, error) {
	return composeFragments(staticIifeHeader, staticFragmentOrder)
}

var (
	staticOnce sync.Once
	staticData string
	staticErr  error
)

// StaticJS returns the static composition a serverless export ships.
func StaticJS() (string, error) {
	staticOnce.Do(func() {
		raw, err := composeStatic()
		if err != nil {
			staticErr = err
			return
		}
		staticData = minify.ServedJS(raw)
	})
	return staticData, staticErr
}

// MustStaticJS returns the static runtime or panics.
func MustStaticJS() string {
	js, err := StaticJS()
	if err != nil {
		panic(err)
	}
	return js
}

const embedIifeHeader = "// GoFastr Core-UI Runtime v0.4, ES2020+ (composed: embed = kernel+signals+widgets-delegators+widgets-boot+boot-embed)\n" +
	"// Assembled by the Go composer (core-ui/runtime/runtime.go composeEmbed) from\n" +
	"// core-ui/runtime/frag/*.js. Served at /__gofastr/embed-runtime.js and loaded\n" +
	"// only inside an embed frame.\n" +
	"(() => {\n" +
	"  'use strict';\n"

var embedFragmentOrder = []string{"document", "kernel", "loader", "signals", "toast", "widgets-delegators", "widgets-boot", "hydrate", "boot", "boot-embed"}

func composeEmbed() (string, error) {
	return composeFragments(embedIifeHeader, embedFragmentOrder)
}

var (
	embedOnce sync.Once
	embedData string
	embedErr  error
)

// EmbedJS returns the embed composition served inside an embed frame.
func EmbedJS() (string, error) {
	embedOnce.Do(func() {
		raw, err := composeEmbed()
		if err != nil {
			embedErr = err
			return
		}
		embedData = minify.ServedJS(raw)
	})
	return embedData, embedErr
}

// MustEmbedJS returns the embed runtime or panics.
func MustEmbedJS() string {
	js, err := EmbedJS()
	if err != nil {
		panic(err)
	}
	return js
}

var (
	embedLoaderOnce sync.Once
	embedLoaderData string
	embedLoaderErr  error
)

// EmbedLoaderJS returns the loader a customer pastes into their own page.
func EmbedLoaderJS() (string, error) {
	embedLoaderOnce.Do(func() {
		raw, err := fs.ReadFile(runtimeAssetsFS, "embed-loader.js")
		if err != nil {
			embedLoaderErr = err
			return
		}
		embedLoaderData = minify.ServedJS(string(raw))
	})
	return embedLoaderData, embedLoaderErr
}

// MustEmbedLoaderJS returns the embed loader or panics.
func MustEmbedLoaderJS() string {
	js, err := EmbedLoaderJS()
	if err != nil {
		panic(err)
	}
	return js
}

var (
	lazyLoaderOnce sync.Once
	lazyLoaderData string
	lazyLoaderErr  error
)

// LazyLoaderJS returns the standalone lazy runtime loader served at /__gofastr/lazy.js.
func LazyLoaderJS() (string, error) {
	lazyLoaderOnce.Do(func() {
		raw, err := fs.ReadFile(runtimeAssetsFS, "lazy-loader.js")
		if err != nil {
			lazyLoaderErr = err
			return
		}
		lazyLoaderData = minify.ServedJS(string(raw))
	})
	return lazyLoaderData, lazyLoaderErr
}

// MustLazyLoaderJS returns the lazy runtime loader or panics.
func MustLazyLoaderJS() string {
	js, err := LazyLoaderJS()
	if err != nil {
		panic(err)
	}
	return js
}

// ColorSchemeJS applies the stored colour scheme and page theme before first paint.
func ColorSchemeJS() (string, error) {
	colorSchemeOnce.Do(func() {
		data, err := fs.ReadFile(runtimeAssetsFS, "colorscheme.js")
		if err != nil {
			colorSchemeErr = err
			return
		}
		colorSchemeSrc = minify.ServedJS(string(data))
	})
	return colorSchemeSrc, colorSchemeErr
}

var (
	colorSchemeOnce sync.Once
	colorSchemeSrc  string
	colorSchemeErr  error
)

// Module returns the served source of an embedded module or registered behaviour.
func Module(name string) (string, bool) {
	if !compute.ValidName(name) {
		return "", false
	}
	if src, ok := embeddedModule(name); ok {
		return src, true
	}
	return registeredModule(name)
}

func readEmbeddedModuleSource(name string) (string, bool) {
	switch name {
	case "rpc":
		return rpcSource(), true
	case "envelope":
		return envelopeSource(), true
	}
	raw, err := fs.ReadFile(runtimeAssetsFS, "src/"+name+".js")
	if err != nil {
		return "", false
	}
	return string(raw), true
}

// ModuleSize returns the byte size of a module, or 0.
func ModuleSize(name string) int {
	src, ok := Module(name)
	if !ok {
		return 0
	}
	return len(src)
}

// ModuleNames returns the sorted embedded modules and registered behaviours.
func ModuleNames() []string {
	out := embeddedModuleNames()
	seen := make(map[string]bool, len(out))
	for _, n := range out {
		seen[n] = true
	}
	for _, e := range registry.Behaviors() {
		if seen[e.Name] {
			panic("runtime: behaviour " + e.Name + " shadows an embedded runtime module of the same name")
		}
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}
