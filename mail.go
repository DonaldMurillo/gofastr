package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/tenant"

	"fieldops/entities"
)

//go:embed templates/email
var emailFiles embed.FS

const (
	sendEmailJob  = "send_email"
	emailAttempts = 5
)

// mailer tells a customer when their job is complete. The email row is written
// in the transaction that completes the job; the outbox then queues its
// delivery, so neither a crash nor a mail outage loses it.
type mailer struct {
	fw        *framework.App
	queue     *queue.DBQueue
	sender    email.Sender
	from      string
	completed email.Template
}

// emailRef is the queue payload: which email, in which company.
type emailRef struct{ Email, Company string }

func newMailer(db *sql.DB) (*mailer, error) {
	files, err := fs.Sub(emailFiles, "templates/email")
	if err != nil {
		return nil, err
	}
	templates, err := email.LoadFromFS(files)
	if err != nil {
		return nil, err
	}
	template, ok := templates["job_completed"]
	if !ok {
		return nil, errors.New("email template job_completed is missing")
	}
	delay, err := time.ParseDuration(getEnv("EMAIL_RETRY_DELAY", "30s"))
	if err != nil {
		return nil, fmt.Errorf("EMAIL_RETRY_DELAY: %w", err)
	}
	q, err := queue.NewDBQueue(db, queue.WithWorkers(2), queue.WithBackoff(delay, time.Hour))
	if err != nil {
		return nil, err
	}
	m := &mailer{queue: q, from: getEnv("MAIL_FROM", "no-reply@fieldops.test"), completed: template}
	if m.sender, err = newSender(); err != nil {
		return nil, err
	}
	q.RegisterHandler(sendEmailJob, m.deliver)
	return m, nil
}

// newSender uses the SMTP server from the environment. Only gofastr dev may
// run without one: anywhere else a missing server would drop mail in silence.
func newSender() (email.Sender, error) {
	host := os.Getenv("SMTP_HOST")
	if host == "" {
		if dev.Enabled() {
			return email.NewLogSender(), nil
		}
		return nil, errors.New("SMTP_HOST is not set: customers could not be emailed")
	}
	port, err := strconv.Atoi(getEnv("SMTP_PORT", "587"))
	if err != nil {
		return nil, fmt.Errorf("SMTP_PORT: %w", err)
	}
	cfg := email.SMTPConfig{
		Host: host, Port: port, Username: os.Getenv("SMTP_USERNAME"), Password: os.Getenv("SMTP_PASSWORD"),
		UseTLS: port == 465,
		// A mail catcher on this machine has no TLS; every other server needs it.
		AllowCleartext: net.ParseIP(host).IsLoopback(),
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return email.NewSMTPSender(cfg), nil
}

func (m *mailer) attach(fw *framework.App) {
	m.fw = fw
	fw.AddQueue(m.queue)
	fw.HookRegistry("jobs").RegisterHook(framework.AfterUpdate, m.jobCompleted)
}

// jobCompleted writes the customer's email next to the status change.
func (m *mailer) jobCompleted(ctx context.Context, data any) error {
	if crud.TransitionFromContext(ctx) != "complete" {
		return nil
	}
	job, ok := data.(map[string]any)
	if !ok {
		return fmt.Errorf("completion email: unexpected record %T", data)
	}
	customer, err := m.fw.MustCrudHandler("customers").GetOne(ctx, fmt.Sprint(job["customerId"]), nil)
	if err != nil {
		return fmt.Errorf("completion email: %w", err)
	}
	address, _ := customer["email"].(string)
	if address == "" {
		return nil
	}
	company, err := m.fw.MustCrudHandler("companies").GetOne(ctx, tenant.GetTenantID(ctx), nil)
	if err != nil {
		return fmt.Errorf("completion email: %w", err)
	}
	msg, err := email.Execute(m.completed, map[string]any{
		"Customer": customer["name"], "Job": job["title"], "Company": company["name"],
	})
	if err != nil {
		return err
	}
	_, err = m.fw.MustCrudHandler("emails").CreateOne(emailWrites(ctx), map[string]any{
		"jobId": job["id"], "recipient": address, "subject": msg.Subject, "textBody": msg.TextBody, "htmlBody": msg.HTMLBody,
	})
	return err
}

// emailWrites lets server code write emails, which no role may.
func emailWrites(ctx context.Context) context.Context {
	return crud.WithElevation(crud.WithServerWrites(ctx), "emails")
}

// enqueue is the outbox consumer: it hands each committed email to the queue.
func (m *mailer) enqueue(ctx context.Context, ev event.Event) error {
	data, _ := ev.Data.(map[string]any)
	if data[event.DataKeyEntity] != "emails" {
		return nil
	}
	record, _ := data["record"].(map[string]any)
	ref := emailRef{Email: fmt.Sprint(record["id"]), Company: fmt.Sprint(data[event.DataKeyTenantID])}
	payload, err := json.Marshal(ref)
	if err != nil {
		return err
	}
	err = m.queue.Enqueue(ctx, queue.Job{Type: sendEmailJob, Payload: payload, UniqueKey: "email:" + ref.Email, MaxAttempts: emailAttempts})
	if errors.Is(err, queue.ErrDuplicateJob) {
		return nil
	}
	return err
}

// deliver sends one email. A returned error makes the queue try again later.
func (m *mailer) deliver(ctx context.Context, job queue.Job) error {
	var ref emailRef
	if err := json.Unmarshal(job.Payload, &ref); err != nil {
		return queue.Permanent(err)
	}
	ctx = tenant.SetTenantID(ctx, ref.Company)
	emails := m.fw.MustCrudHandler("emails")
	row, err := emails.GetOne(ctx, ref.Email, nil)
	if crud.IsNotFound(err) {
		return queue.Permanent(err)
	} else if err != nil {
		return err
	}
	if row["status"] == entities.EmailSent {
		return nil
	}
	text := func(key string) string { s, _ := row[key].(string); return s }
	sendErr := m.sender.Send(ctx, email.Email{
		From: m.from, To: []string{text("recipient")}, Subject: text("subject"), TextBody: text("textBody"), HTMLBody: text("htmlBody"),
	})
	change := map[string]any{"attempts": job.Attempts, "status": entities.EmailSent, "sentAt": time.Now().UTC().Format(time.RFC3339), "lastError": ""}
	if sendErr != nil {
		change = map[string]any{"attempts": job.Attempts, "status": entities.EmailRetrying, "lastError": sendErr.Error()}
		if job.Attempts >= emailAttempts {
			change["status"] = entities.EmailFailed
		}
	}
	if _, err := emails.UpdateOne(emailWrites(ctx), ref.Email, change); err != nil && sendErr == nil {
		m.fw.Logger().ErrorContext(ctx, "email sent but not recorded", "email", ref.Email, "error", err)
	}
	return sendErr
}
