# Email (`battery/email`)

`battery/email` sends transactional email over SMTP and renders Go templates. It is a plain Go library with no app-level option — construct a `Sender` and call `Send` from a hook, handler, or background queue worker.

Two senders share the `Sender` interface: `SMTPSender` for production and `LogSender` for local development.

## Quickstart

```go
import "github.com/DonaldMurillo/gofastr/battery/email"

sender := email.NewSMTPSender(email.SMTPConfig{
	Host:     "smtp.example.com",
	Port:     587,
	Username: "postmaster@example.com",
	Password: os.Getenv("SMTP_PASSWORD"),
})

err := sender.Send(ctx, email.Email{
	From:     "no-reply@example.com",
	To:       []string{"user@example.com"},
	Subject:  "Welcome",
	TextBody: "Thanks for signing up.",
})
```

For development (writes to stdout with `email.RedactBody` removing URLs whose query or fragment carries `token`/`code`/`key`/`secret`/`password` and `Bearer` values across `Subject`, bodies, and headers after stripping unsafe codepoints, and withholding sensitive headers):

<!-- gofastr:compile
stmt: _ = sender
import "github.com/DonaldMurillo/gofastr/battery/email"
-->
```go
sender := email.NewLogSender()
```

## Security and SMTP defaults

- **TLS required by default:** `UseTLS: true` uses implicit TLS (port 465); `false` upgrades via `STARTTLS`. `AllowCleartext` defaults to `false`, so sending fails closed rather than transmitting mail in plaintext.
- **Header-injection & MIME safety:** refuses C0 control bytes (CR, LF, NUL), DEL, C1 and invisible/bidi codepoints, and invalid UTF-8 (raw or decoded from RFC 2047 encoded words, failing closed on unsupported charsets) in all address, subject, custom header, and attachment metadata fields; rejects reserved header overrides (`From`, `To`, `Cc`, `Bcc`, `Resent-Bcc`, `Subject`, `Content-Type`, `Content-Transfer-Encoding`, `MIME-Version`) in `Headers`; `email.ValidateAddress` and `SMTPSender`'s `From` accept one RFC 5322 mailbox only (refusing group syntax and comma forms); and multipart containers use cryptographically random MIME boundaries.
- **Encoding & context:** automatically handles RFC 2047 non-ASCII subjects/display names, RFC 2231 attachment filenames, quoted-printable bodies, `Date`/`Message-ID` headers, `DialTimeout` (default 10s), and context cancellation (closing the connection before `DATA` acceptance; ignoring post-`250` `QUIT` failures so retries don't double-send).
- **Multipart & attachments:** setting both `TextBody` and `HTMLBody` sends `multipart/alternative`; adding `Attachments` wraps the message in `multipart/mixed`.
- **Errors:** every refusal and transport failure from the built-in senders wraps `email.ErrSendFailed`: a bad header or address, no recipients, a dial or TLS failure, a relay without `STARTTLS` while `AllowCleartext` is off, an unsupported `AUTH` mechanism, or a cancelled context. Test with `errors.Is(err, email.ErrSendFailed)`; the wrapped text says which step failed.

## Templates

Load paired `.txt` / `.html` (plus `Subject: ` line or `.subject` file) templates from disk or an embedded `fs.FS`:

```go
tmpls, err := email.LoadFromDir("templates/email") // or email.LoadFromFS(...)
msg, err := email.Execute(tmpls["welcome"], map[string]any{"Name": "Carol"})
msg.From = "no-reply@example.com"
msg.To = []string{user.Email}
err = sender.Send(ctx, msg)
```

Both loaders treat a leading `Subject: ` line in either body file as metadata and remove it from that body. The first non-empty subject wins: the trimmed `.subject` file, then the `.txt` subject line, then the `.html` subject line. A body without a leading subject line is left unchanged by the loader.

`Execute` renders `Subject` and `TextBody` with `text/template` and `HTMLBody` with `html/template`. Preview templates with sample data inside `battery/admin` via `Config.EmailPreviews` (see [Admin email previews](admin.md#email-previews)).

## Common mistakes

- **Flipping `AllowCleartext: true` when a relay lacks STARTTLS:** use a TLS-capable relay or port 465 (`UseTLS: true`) instead of sending plaintext credentials and messages.
- **Shipping `NewLogSender()` in production.** Use a delivery service in production. In subjects and bodies, `LogSender` redacts bearer tokens and links whose query parameter names contain `token`, `code`, `key`, `secret` or `password`. Logs can still contain personal data and other credentials, including usernames and passwords embedded in URLs.
- **Forgetting `From` and `To` after `email.Execute`:** templates only fill subject and bodies.
- **Passing unvalidated user strings into `Email.To`:** validate addresses up front with `email.ValidateAddress`.
