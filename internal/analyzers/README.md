# Repo analyzers

The analyzers here are `go/analysis` passes, each for one bug shape
that showed up more than once in this repo. They read types, which is
why they are vet checks; a rule that only matches text belongs in the
contracts pipeline (`framework/contracts`) instead. `allow`, `names`,
`suite` and `internal` hold the marker guard, the name list, the
registered set and the shared helpers.

## How they run

`internal/analyzers/suite` registers the set (registry entry
`contracts.suite`): the repo's own analyzers, each wrapped in
`allow.Guard`, then ten stock `x/tools` passes (atomicalign,
deepequalerrors, hostport, nilness, reflectvaluecompare, scannererr,
sortslice, sqlrowserr, unusedwrite, waitgroup).

- `make analyze` builds `cmd/vettool` and, through `cmd/affected`, runs
  `go vet -vettool` over the packages a change affects, then again for
  Windows and darwin where their files differ. A change under
  `internal/analyzers/` or `cmd/vettool/` vets every package. CI
  runs the same thing, and the pre-push hook runs it over the packages you
  changed.
- `gofastr verify` runs the same set over an app, with the gofastr
  binary as the vettool.

To silence one site that has the shape on purpose, put
`//gofastr:allow(<name>) <reason>` at the end of the reported line, or
alone on the line above it. The reason is required, and the marker must
be the first text in its comment. `allow-file` waives contracts rules
only, never an analyzer. The names a marker accepts are in
`internal/analyzers/names`; the marker rules are the registry entry
`contracts.config`.

What each analyzer fires on, what it stays quiet on, and why, is its
registry entry, each rule naming the test that holds it:

```
go run ./cmd/primitives show tools.analyzers.<package>
```

The helpers they share are `tools.analyzers.internal.*` (astx,
dominance, logsink, pathflow, readsrc, rwcall). A finding's message
names the fix.

A new analyzer gets a `tools.analyzers.<package>` entry, a
`names.Analyzers` entry, its `allow.Guard` registration in `suite.go`,
and a row below.

## Index

The name is the one a marker uses. Where it differs from the package,
the package is in brackets.

| Name | What it catches |
| --- | --- |
| asciifold | A registry lookup keyed on `strings.ToLower`/`ToUpper`, or two folds compared: Unicode folding maps look-alikes onto ASCII. |
| atomicwrite [appguard] | A direct `os.WriteFile` call writing a durable state, config, manifest, or JSON/YAML/TOML file instead of temp-file + rename. |
| authpresence | An Authorization header's presence used as a scheme test, and a cookie list that reads the bare name before its `__Host-`/`__Secure-` twin. |
| bareduration | A bare integer constant passed as a `time.Duration`, which counts nanoseconds. |
| callbackunderlock | A callback (func field, map element) called while a `sync` mutex is held. |
| clienttimeout [hygiene] | An `http.Client` with no Timeout, `http.Get`/`Post`/`Head`/`PostForm`, or `http.DefaultClient`, in a file with no context deadline. |
| combinedparse | Merged stdout and stderr parsed or compared as a value, so a warning on stderr changes the result. |
| compositekey | A map or store key joined with a control-character separator, or printed with `%v` from a value with no stable print. |
| controlbytes | A request-derived string reaching a log, header, span, SMTP or redirect sink with no control-byte scrub. |
| credfetch | A credential-bearing request sent on a client with no CheckRedirect, so a redirect re-sends the credential to another host. |
| deferreset | State set before a call that can panic and reset after it outside a defer. |
| discardeddecode | `_ = json.Unmarshal`, `Decode`, `ParseForm` and similar, so the zero value goes on as data; and a dropped encode error. |
| discardederr | A method call with three or more results whose trailing error is dropped while the other results are used. |
| discardmutator | A dropped result from a security-state mutation (Delete, Revoke, Mark*) followed by a success response. |
| divlimit | Division by a caller-supplied page size or limit with no zero guard. |
| doublewrite | A response write after a deferred response write was armed. |
| embedskip | A reflect field walk that maps fields by tag and skips embedded structs, and three tag-binder gaps. |
| emitident | A name formatted into an identifier slot of generated Go, SQL, CSS, JS/TS or a route path with no identifier check. |
| emptyerrbranch [hygiene] | An `if err != nil {}` with an empty body. |
| errleak | Internal error text sent to a client: on a 5xx, in a JSON-RPC internal error, or encoding/json's own decode text. |
| fanoutreq | One backend call per cookie, header value or form value, with no cap on how many. |
| fieldtypeswitch | A switch on `schema.FieldType` or `schema.AutoGenerate` that misses a constant and has no default. |
| fixedtmp | A constant or pid-based path under the shared temp directory that is created, made or run. |
| floatnum | JSON decoded into `any` without UseNumber, so integers past 2^53 lose digits. |
| fmtformat | URL-encoder output (`url.Values.Encode`, `url.QueryEscape`, `url.PathEscape`) used as a `fmt` format string, where `%XX` escapes are read as verbs. |
| globalstate [appguard] | An unlocked write or delete on a package-level map inside an HTTP handler, risking fatal concurrent map write panics. |
| growmap | A long-lived map a request grows by caller identity with no cap, sweep or release. |
| guardbypass | A direct call to an interface method that a recover guard already wraps. |
| hookedread | A crud read or write in framework/entityui or battery/admin without `crud.WithReadHooks`. |
| intwrap | Integer wraps past a range check: unsigned to signed, abs negation, float bounds, and Duration, `cap+1` and offset arithmetic. |
| iounderlock | Database or network I/O while a `sync` mutex is held. |
| keytrim | `strings.TrimSpace` on an id or tenant value that is then used as a key. |
| laxcoerce | A failed type assertion on a `map[string]any` entry treated as "not sent", and NULL and unreadable folded into one zero. |
| laxenvelope | A type decoded strictly at one site and with plain `encoding/json` at another. |
| layoutfunc | A route-state read in a layout build outside a RouteArea closure. |
| listheader | `Header.Get` of a list header (Connection, Vary, Accept-Encoding, ...) whose tokens are then read. |
| mapwriter | Output whose order follows Go's random map iteration. |
| multipartparse | ParseForm in a function that accepts multipart/form-data but never reads a multipart body. |
| negdur | A caller-supplied duration whose zero test sends a negative value to the default or no-expiry arm. |
| nilmapwrite | An exported function that writes into a map parameter that may be nil. |
| nonfinite | A `strconv.ParseFloat` result kept with no NaN/Inf check. |
| nostore | A per-caller 2xx body with no `Cache-Control: no-store` or `private`. |
| nowaitdelay | An `exec.CommandContext` child with captured output started with no WaitDelay. |
| nowritedeadline [unseated] | A stream write with no write deadline, or a deadline left armed in a parked stream. |
| nullarray | A possibly nil slice in a JSON field the wire schema requires to be an array. |
| optzero | A numeric option that lets 0 or a negative replace a nonzero default. |
| poisonedconn | A session reset on a pinned `*sql.Conn` whose failure returns the connection to the pool dirty. |
| quoteident | `query.QuoteIdent` outside core/query, where `query.QuoteFolded` is the spelling. |
| ratelimitkey | A per-IP rate-limit key built from the full client address instead of the IPv6 /64. |
| rawtext | User-facing text that skips the i18n catalog: error bodies, page text, native OS text. |
| readscopebuilder | `framework/crud` code reading `Exposure.ReadScope`, `ReadScope.Filter`, `ReadScope.Unrestricted`, or using `entityReadScope` outside the `read_scope` helpers. |
| recovercallback | A host callback called on a goroutine, timer or read loop with no recover. |
| recoverlog | A `recover()` value logged with no control-byte scrub. |
| recoverwrite | A deferred recover that writes a response without checking whether one had started. |
| reflectset | A reflect `Set*` on a struct field value with no CanSet check. |
| reqparamlimit | A request map's limit-shaped value passed unclamped to a limit parameter. |
| resolvedial | An SSRF guard that checks a resolved host, then lets the transport resolve it again to dial. |
| retainwrite | An `io.Writer` or `battery/log` sink stores or queues the caller's byte slice or a subslice without copying it. |
| rootread | A read under a caller-supplied root whose containment is lexical only, so a symlink leads out. |
| rootwrite | The same for writes, removes, renames and links; and a zip entry name with no `path.Clean`. |
| rsakeysize | An RSA key from input with no upper bound on the modulus size. |
| sanitizefix | A scrub that removes a multi-character match in one pass, so the pieces rejoin. |
| secretcompare | A client-supplied credential compared with `==` instead of a constant-time compare. |
| settlectx | An outcome write on the cancellable context the work ran under, so shutdown drops it. |
| setupexit | `log.Fatal`, `os.Exit` or `syscall.Exit` outside `func main`, or a call statement in setup code that drops an error, in a package main that hands off to `framework.Main` or `framework.MainFunc`. |
| siblingresult | A call that blanks a result its function marks `//gofastr:mustuse`. |
| silentskip | A loop that waits and retries past an error without reading it. |
| statusrange | A status reaching WriteHeader or `http.Error` with no proof it is in 100-999. |
| textbind | Request text bound into SQL with no check that Postgres can store it (valid UTF-8, no NUL). |
| tightenshared | An owner-only chmod of a caller-named directory that the create call may not have made. |
| timestampid | An id, token, session or key minted from the clock. |
| txmultiwrite [appguard] | Two or more sequential SQL DML writes on `*sql.DB` in one block without wrapping them in a `*sql.Tx` transaction. |
| unboundedbody | An inbound request body read or parsed with no size cap. |
| unboundedresp | An outbound response body read to EOF with no size cap. |
| unrechecked [unseated] | A long-lived stream that never re-checks its principal or its connect-time decisions. |
| unseated | A long-lived stream admitted with no seat from core/stream's seat policy. |
| wallclockdate [appguard] | A calendar-day calculation (`Format("2006-01-02")`, `Weekday`, `YearDay`, `ISOWeek`, `Truncate(24*time.Hour)`) directly on local `time.Now()` without `.UTC()` or `.In(loc)`. |
| wireomitempty [appguard] | A non-pointer integer index, position, sort-order, slot, priority, or exit-code struct field tagged `json:"...,omitempty"` or `omitzero`, silently dropping valid 0 values. |
| worldreadable | State or secret files and directories created with group or other permission bits. |
| wrapwriter | A ResponseWriter wrapper with no Unwrap, one that latches on some send paths only, or a header changed after the next handler ran. |

One analyzer has fixture tests and is not registered. The reason is the
`fmtformat-promoted-testgap-held-back` decision on `contracts.suite`:

| Name | What it catches | Why it is held back |
| --- | --- | --- |
| testgap | A validator's enumerated values that no test literal exercises. | 40 findings; it measures test quality and is not an invariant. |

## Lints and gates outside this directory

Other checks hold the same kind of rule outside the vet suite. Each has
its own registry entry.

| Where | What | Registry entry |
| --- | --- | --- |
| `framework/contracts` | The `GOFASTR` rules `gofastr verify` runs. Rules that read SQL strings or file text, not types, live here (catalog: `framework/contracts/catalog.go`). | `contracts.analyzers.*` |
| `core-ui/check` | The `.ui.go` subset lint and the `core-ui/html` accessibility lint. | `check` |
| `core-ui/check` | No inline script or style under the default CSP: LintNoInlineScripts, LintNoInlineStyles. | `check.csp` |
| `core-ui/check` | JavaScript idioms in the runtime and every registered behaviour: LintNoVarJS, LintLegacyIdioms, LintLayerPrefixJS, LintLayerPrefixGo, LintKeyGuard, LintClipboardAwait, LintFormClobber, LintDateUTCYear, LintNumberFill, LintReplaceFill, LintRuntimeProse. | `check.js` |
| `core-ui/check` | Runtime bug shapes: LintSelectorInterpolation, LintRegistryOwnProps, LintResponseMountedAfterOK, LintAttributePathSegments, LintSelectorBareArgGuarded, LintCookieConcat, LintModuleURLShape, LintStorageKeyRaw, LintDecodeURIRaw, LintProtoKeyWrite, LintTrustedTypesSinks. | `check.runtimeshapes` |
| `core-ui/check` | Single Constructable Stylesheet adoption sink: LintAdoptedStylesSinks. | `runtime/adopted-css-is-single-sink` |
| `core-ui/check` | Single `X-Gofastr-CSS` partial header writer: LintPartialCSSHeaderWriter. | `uihost.navigation/partial-css-header-is-single-writer` |

Some bugs live only in code the repo generates, where no analyzer over
the repo can see them. These tests write the output to a temp module
and run the repo vettool over it:

- `cmd/gofastr/internal/generatecmd.TestGeneratedCLIPassesRepoVettool`:
  the generated customer CLI, plus a direct check that a spec summary
  with terminal-control bytes is never printed as is.
- `cmd/gofastr/internal/appgen.TestGeneratedCLIWithStatesPassesRepoVettool`,
  `TestGeneratedStylesPassRepoVettool`, `TestSDKRepoParity` and
  `TestUnionApp`: the entity CLI with moves, `gen styles` output, the
  generated SDK repository and a generated app.
- `cmd/gofastr.TestExampleAppSpecsBoot`: every example app spec.

The docs have gates of their own, in `framework/docs`:

- `TestDocExamplesPassSecurityRules` runs the contracts security rules
  over the compile-marked snippets, and
  `TestDocExamplesNeverRedirectToReferer` fails on a snippet that
  redirects to a bare `r.Referer()`.
- `TestDocsNameRealIdentifiers`, `TestRepoDocsNameRealIdentifiers` and
  `TestGoCommentsNameRealIdentifiers` fail on a backticked
  package-qualified name or type member, in the docs, repo markdown or
  Go comments, that neither the repo nor the standard library declares. A sentence saying the name is
  gone is skipped, and a deliberate exception goes in `identAllowed` with
  its reason.
- `TestAttrRowsSpellDoubleBraceFills` refuses a `{x}` or `%s` fill token
  in the `data-*` attribute tables of
  `framework/docs/content/runtime-contract.md`, where the runtime fills
  `{{x}}`.
