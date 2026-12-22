# Friction log: cold-start run 3

Elapsed times are minutes since the clock started, just before `go install`.
"go doc" means `go doc <package>.<Name>` signatures and comments, which `gofastr docs ui-new-components`
tells users to run. No framework source file was opened.

| When | Trying to | What happened and what I tried | What worked | Doc or command that helped, or was missing |
|---|---|---|---|---|
| 4 min | Learn the generated wiring by running `gofastr generate app` on a scratch spec | `app.admin.roles`, shown in the docs' top-level example, is refused: `unknown key "roles" in app.admin` | Dropped the key | `gofastr docs app-spec` contradicts the CLI |
| 4 min | Find the shape of `Exposure.ReadScope` for "technicians see their own jobs" | Eight topics mention it and `access-control` links to `entity-declarations` for it, which never shows its fields. Guessing `field`/`equals` in a spec was refused | `BeforeList` and `BeforeGet` hooks | Missing: any `ReadScope` example |
| 5 min | Show a customer's sites and jobs on its page | `entityui` docs say a record page has a Related tab, but nothing appeared | `.RelatedAt("sites", "/sites")`; app pages show none unless named | Only go doc says so; `gofastr docs entityui` does not |
