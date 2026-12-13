package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// ErrUnsafeRecipient reports a recipient or from address email.ValidateAddress refuses.
var ErrUnsafeRecipient = errors.New("notify: unsafe recipient address")

// ErrInvalidAttachments reports an attachments entry that is not []email.Attachment.
var ErrInvalidAttachments = errors.New("notify: attachments must be []email.Attachment")

// EmailChannel adapts a battery/email Sender to the Channel interface.
type EmailChannel struct {
	sender  email.Sender
	from    string
	channel string
}

// EmailChannelOption configures the email adapter.
type EmailChannelOption func(*EmailChannel)

// WithEmailChannelName overrides the registered name (default "email").
func WithEmailChannelName(name string) EmailChannelOption {
	return func(c *EmailChannel) { c.channel = name }
}

// NewEmailChannel wraps sender, sending from the from address.
func NewEmailChannel(sender email.Sender, from string, opts ...EmailChannelOption) *EmailChannel {
	c := &EmailChannel{sender: sender, from: from, channel: "email"}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Name implements Channel.
func (c *EmailChannel) Name() string { return c.channel }

// Send implements Channel.
func (c *EmailChannel) Send(ctx context.Context, n Notification, r Rendered) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("notify: email channel: sender panicked: %s", textsafe.Recovered(v))
		}
	}()
	if n.To.Email == "" {
		return nil
	}
	if err := c.validateEnvelope(n.To.Email, r); err != nil {
		return err
	}
	headers, err := extractEmailHeaders(r.Extra)
	if err != nil {
		return err
	}
	attachments, err := extractEmailAttachments(r.Extra)
	if err != nil {
		return err
	}
	msg := email.Email{
		To:          []string{n.To.Email},
		From:        c.from,
		Subject:     r.Subject,
		TextBody:    r.TextBody,
		HTMLBody:    r.HTMLBody,
		Headers:     headers,
		Attachments: attachments,
	}
	return c.sender.Send(ctx, msg)
}

func (c *EmailChannel) validateEnvelope(to string, r Rendered) error {
	if _, ok := r.Extra["from"]; ok {
		return fmt.Errorf("%w: rendered 'from' override not allowed", ErrUnsafeHeader)
	}
	if err := assertSafeAddress("to", to); err != nil {
		return err
	}
	if c.from != "" {
		if err := assertSafeAddress("from", c.from); err != nil {
			return err
		}
	}
	return assertSafeHeaderValue("subject", r.Subject)
}

func extractEmailHeaders(extra map[string]any) (map[string]string, error) {
	raw, ok := extra["headers"]
	if !ok {
		return nil, nil
	}
	hdr, ok := raw.(map[string]string)
	if !ok {
		return nil, fmt.Errorf("%w: headers must be map[string]string", ErrUnsafeHeader)
	}
	if err := validateCustomHeaders(hdr); err != nil {
		return nil, err
	}
	return hdr, nil
}

func extractEmailAttachments(extra map[string]any) ([]email.Attachment, error) {
	raw, present := extra["attachments"]
	if !present {
		return nil, nil
	}
	attachments, ok := raw.([]email.Attachment)
	if !ok {
		return nil, ErrInvalidAttachments
	}
	for _, att := range attachments {
		if err := assertSafeHeaderValue("attachment filename", att.Filename); err != nil {
			return nil, err
		}
		if err := assertSafeHeaderValue("attachment content-type", att.ContentType); err != nil {
			return nil, err
		}
	}
	return attachments, nil
}

// ErrUnsafeHeader reports a rendered header email.ValidateHeaders refuses, or a Sender or Reply-To override.
var ErrUnsafeHeader = errors.New("notify: unsafe header")

func validateCustomHeaders(h map[string]string) error {
	if err := email.ValidateHeaders(h); err != nil {
		return fmt.Errorf("%w: %v", ErrUnsafeHeader, err)
	}
	for k := range h {
		switch strings.ToLower(k) {
		case "sender", "reply-to", "return-path", "resent-from", "resent-sender", "resent-to", "resent-cc", "resent-reply-to":
			return fmt.Errorf("%w: reserved header %q cannot be overridden via Extra.headers", ErrUnsafeHeader, k)
		}
	}
	return nil
}

func assertSafeHeaderValue(field, value string) error {
	if !utf8.ValidString(value) || strings.ContainsFunc(value, textsafe.IsUnsafe) {
		return fmt.Errorf("%w: %s contains unsafe control or invisible character", ErrUnsafeHeader, field)
	}
	return nil
}

func assertSafeAddress(field, addr string) error {
	if err := email.ValidateAddress(addr); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrUnsafeRecipient, field, err)
	}
	return nil
}
