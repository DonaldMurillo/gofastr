package main

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

//go:embed templates/email
var emailTemplates embed.FS

const (
	completedMailJob  = "job_completed_email"
	completedAttempts = 5
)

type completedMail struct {
	TenantID string `json:"tenant_id"`
	JobID    string `json:"job_id"`
}

// mailer emails customers when their job is completed: the outbox carries the committed change
// to the queue, and the queue retries the send.
type mailer struct {
	app       *framework.App // set once the app exists
	queue     *queue.DBQueue
	sender    email.Sender
	from      string
	templates map[string]email.Template
}

func newMailer(db *sql.DB) (*mailer, error) {
	retry, err := time.ParseDuration(getEnv("MAIL_RETRY_DELAY", "30s"))
	if err != nil {
		return nil, fmt.Errorf("MAIL_RETRY_DELAY: %w", err)
	}
	q, err := queue.NewDBQueue(db, queue.WithWorkers(2), queue.WithBackoff(retry, time.Hour))
	if err != nil {
		return nil, err
	}
	files, err := fs.Sub(emailTemplates, "templates/email")
	if err != nil {
		return nil, err
	}
	templates, err := email.LoadFromFS(files)
	if err != nil {
		return nil, err
	}
	sender, err := newSender()
	if err != nil {
		return nil, err
	}
	m := &mailer{queue: q, sender: sender, from: getEnv("MAIL_FROM", "no-reply@example.com"), templates: templates}
	q.RegisterHandler(completedMailJob, m.send)
	return m, nil
}

// newSender picks SMTP when SMTP_HOST is set and the log in development. In production without
// SMTP_HOST every send fails, so mail stays in the queue instead of vanishing.
func newSender() (email.Sender, error) {
	host := getEnv("SMTP_HOST", "")
	if host == "" {
		if dev.Enabled() {
			return email.NewLogSender(), nil
		}
		slog.Warn("SMTP_HOST is not set: customer emails will fail")
		return unconfiguredSender{}, nil
	}
	port, err := strconv.Atoi(getEnv("SMTP_PORT", "587"))
	if err != nil {
		return nil, fmt.Errorf("SMTP_PORT: %w", err)
	}
	cfg := email.SMTPConfig{
		Host: host, Port: port, Username: getEnv("SMTP_USERNAME", ""), Password: getEnv("SMTP_PASSWORD", ""),
		UseTLS:         port == 465,
		AllowCleartext: getEnv("SMTP_ALLOW_CLEARTEXT", "") == "true", // for a local mail catcher only
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return email.NewSMTPSender(cfg), nil
}

type unconfiguredSender struct{}

func (unconfiguredSender) Send(context.Context, email.Email) error {
	return errors.New("SMTP_HOST is not set")
}

// onJobUpdated is the durable consumer that queues one email per completed job.
func (m *mailer) onJobUpdated(ctx context.Context, ev event.Event) error {
	data, _ := ev.Data.(map[string]any)
	record, _ := data["record"].(map[string]any)
	tenantID, _ := data[event.DataKeyTenantID].(string)
	if data[event.DataKeyEntity] != "jobs" || record["status"] != "completed" || tenantID == "" {
		return nil
	}
	mail := completedMail{TenantID: tenantID, JobID: fmt.Sprint(record["id"])}
	ctx = tenant.SetTenantID(ctx, tenantID)
	existing, err := m.emailRow(ctx, mail.JobID)
	if err != nil {
		return err
	}
	if existing == nil {
		_, err := m.app.MustCrudHandler("emails").CreateOne(ctx, map[string]any{
			"jobId": mail.JobID, "subject": "Completed: " + truncate(fmt.Sprint(record["title"]), 280),
		})
		if err != nil {
			return err
		}
	} else if existing["status"] != "queued" {
		return nil
	}
	payload, err := json.Marshal(mail)
	if err != nil {
		return err
	}
	err = m.queue.Enqueue(ctx, queue.Job{Type: completedMailJob, Payload: payload, UniqueKey: "completed:" + mail.JobID, MaxAttempts: completedAttempts})
	if errors.Is(err, queue.ErrDuplicateJob) {
		return nil
	}
	return err
}

func (m *mailer) emailRow(ctx context.Context, jobID string) (map[string]any, error) {
	rows, err := m.app.MustCrudHandler("emails").ListAll(ctx, crud.ListOptions{
		Filters: []filter.ParsedFilter{{Field: "job_id", Op: filter.OpEq, Value: jobID}}, Limit: 1,
	})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return rows[0], nil
}

// send is the queue handler. A returned error makes the queue retry.
func (m *mailer) send(ctx context.Context, job queue.Job) error {
	var mail completedMail
	if err := json.Unmarshal(job.Payload, &mail); err != nil {
		return queue.Permanent(err)
	}
	ctx = tenant.SetTenantID(ctx, mail.TenantID)
	emails := m.app.MustCrudHandler("emails")
	row, err := m.emailRow(ctx, mail.JobID)
	if err != nil {
		return err
	}
	if row == nil || row["status"] == "sent" || row["status"] == "skipped" {
		return nil
	}
	id := fmt.Sprint(row["id"])
	work, err := m.app.MustCrudHandler("jobs").GetOne(ctx, mail.JobID, []string{"customer"})
	if crud.IsNotFound(err) {
		_, err = emails.UpdateOne(ctx, id, map[string]any{"status": "skipped"})
		return err
	} else if err != nil {
		return err
	}
	customer, _ := work["customer"].(map[string]any)
	to, _ := customer["email"].(string)
	if email.ValidateAddress(to) != nil {
		_, err = emails.UpdateOne(ctx, id, map[string]any{"status": "skipped"})
		return err
	}
	msg, err := email.Execute(m.templates["job_completed"], map[string]any{"Customer": customer["name"], "Job": work["title"]})
	if err != nil {
		return queue.Permanent(err)
	}
	msg.From, msg.To = m.from, []string{to}
	attempt := map[string]any{"recipient": to, "attempts": job.Attempts}
	sendErr := m.sender.Send(ctx, msg)
	switch {
	case sendErr == nil:
		attempt["status"], attempt["sentAt"] = "sent", time.Now().UTC().Format(time.RFC3339)
	case job.Attempts >= completedAttempts:
		attempt["status"] = "failed"
	}
	if _, err := emails.UpdateOne(ctx, id, attempt); err != nil {
		slog.ErrorContext(ctx, "record email attempt", "error", err)
	}
	return sendErr
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
