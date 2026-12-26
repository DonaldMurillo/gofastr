package main

import (
	"context"
	"fmt"
	stdhtml "html"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/email"
)

// Meridian's mails, as the admin's Emails page previews them: the
// welcome a new account gets and the invoice mail the billing queue
// sends. Each renders from a fixed sample, so the page never reads a
// real customer.

func renderWelcomePreview(name, workspace, link string) email.Email {
	return email.Email{
		Subject:  "Welcome to Meridian, " + name,
		TextBody: "Hi " + name + ",\n\nYour workspace " + workspace + " is ready. Sign in at " + link + " to add your first customer.\n\nThe Meridian team",
		HTMLBody: fmt.Sprintf("<h1>Welcome, %s</h1>\n<p>Your workspace <strong>%s</strong> is ready.</p>\n<p><a href=\"%s\">Sign in</a> to add your first customer.</p>\n<p>The Meridian team</p>",
			stdhtml.EscapeString(name), stdhtml.EscapeString(workspace), stdhtml.EscapeString(link)),
	}
}

func renderInvoicePreview(number, amount, due, link string) email.Email {
	return email.Email{
		Subject:  "Invoice " + number + " from Meridian",
		TextBody: "Invoice " + number + " for " + amount + " is due on " + due + ".\n\nView it at " + link + ".",
		HTMLBody: fmt.Sprintf("<h1>Invoice %s</h1>\n<table>\n<tr><th>Amount</th><td>%s</td></tr>\n<tr><th>Due</th><td>%s</td></tr>\n</table>\n<p><a href=\"%s\">View the invoice</a></p>",
			stdhtml.EscapeString(number), stdhtml.EscapeString(amount), stdhtml.EscapeString(due), stdhtml.EscapeString(link)),
	}
}

// adminEmails are the previews the admin's Emails page draws.
func adminEmails() []admin.EmailPreview {
	return []admin.EmailPreview{
		{Name: "welcome", Render: func(context.Context) (email.Email, error) {
			return renderWelcomePreview("Ada", "Acme Corp", "https://meridian.example/login"), nil
		}},
		{Name: "invoice", Render: func(context.Context) (email.Email, error) {
			return renderInvoicePreview("INV-1042", "$1,240.00", "1 Nov 2026", "https://meridian.example/invoices/1042"), nil
		}},
	}
}
