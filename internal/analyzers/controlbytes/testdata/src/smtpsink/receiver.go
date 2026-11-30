package smtpsink

import "strings"

type mailer struct{ from string }

// A receiver field is operator configuration: quiet at the header writer.
func (m *mailer) writeFrom(b *strings.Builder) {
	b.WriteString("From: " + m.from + "\r\n")
}
