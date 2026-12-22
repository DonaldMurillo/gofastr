package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/event"
)

const (
	mailEvent    = "customer_email.queued"
	mailJob      = "customer_email"
	mailAttempts = 6
)

type mailRef struct {
	ID      string `json:"id"`
	Company string `json:"company"`
}

// mailer emails a customer when their job is completed. The email row and its
// outbox event commit with the status change. The outbox hands the email to
// the queue, and the queue sends it and retries.
type mailer struct {
	app    *framework.App
	queue  *queue.DBQueue
	sender email.Sender
	from   string
}

func newMailer(fw *framework.App, sqlDB *sql.DB) (*mailer, error) {
	q, err := queue.NewDBQueue(sqlDB, queue.WithWorkers(2),
		queue.WithRetrySchedule(2*time.Second, 10*time.Second, time.Minute, 10*time.Minute, time.Hour))
	if err != nil {
		return nil, err
	}
	sender, err := newSender()
	if err != nil {
		return nil, err
	}
	m := &mailer{app: fw, queue: q, sender: sender, from: getEnv("MAIL_FROM", "no-reply@fieldops.example")}
	q.RegisterHandler(mailJob, m.send)
	fw.AddQueue(q)
	fw.Outbox().Consume("mailer", mailEvent, m.enqueue)
	fw.HookRegistry("jobs").RegisterHook(framework.AfterUpdate, m.onJobUpdate)
	return m, nil
}

// newSender talks to SMTP_HOST, or logs each email when none is set.
func newSender() (email.Sender, error) {
	host := os.Getenv("SMTP_HOST")
	if host == "" {
		return email.NewLogSender(), nil
	}
	port, err := strconv.Atoi(getEnv("SMTP_PORT", "587"))
	if err != nil {
		return nil, fmt.Errorf("SMTP_PORT: %w", err)
	}
	cfg := email.SMTPConfig{
		Host: host, Port: port, Username: os.Getenv("SMTP_USER"), Password: os.Getenv("SMTP_PASSWORD"),
		UseTLS: port == 465, AllowCleartext: os.Getenv("SMTP_ALLOW_CLEARTEXT") == "true",
	}
	return email.NewSMTPSender(cfg), cfg.Validate()
}

func (m *mailer) onJobUpdate(ctx context.Context, data any) error {
	if framework.TransitionFromContext(ctx) != "complete" {
		return nil
	}
	job := data.(map[string]any)
	customer, err := m.app.MustCrudHandler("customers").GetOne(ctx, fmt.Sprint(job["customerId"]), nil)
	if err != nil {
		return fmt.Errorf("load customer: %w", err)
	}
	to, _ := customer["email"].(string)
	if email.ValidateAddress(to) != nil {
		return nil // nobody to write to
	}
	row, err := m.app.MustCrudHandler("customer_emails").CreateOne(ctx, map[string]any{
		"jobId": job["id"], "recipient": to,
		"subject": fmt.Sprintf("Your job is complete: %v", job["title"]),
		"body":    fmt.Sprintf("Hello %v,\n\nWe have finished \"%v\". Thank you for your business.\n", customer["name"], job["title"]),
	})
	if err != nil {
		return fmt.Errorf("store email: %w", err)
	}
	tx, ok := framework.TxFromContext(ctx)
	if !ok {
		return errors.New("no transaction on the job update")
	}
	if _, err := m.app.Outbox().Append(ctx, tx, mailEvent, mailRef{ID: fmt.Sprint(row["id"]), Company: framework.GetTenantID(ctx)}); err != nil {
		return err
	}
	if after, ok := db.CommitQueueFromContext(ctx); ok {
		after.Add(m.app.Outbox().Nudge)
	}
	return nil
}

func (m *mailer) enqueue(ctx context.Context, ev event.Event) error {
	payload, err := json.Marshal(ev.Data)
	if err != nil {
		return err
	}
	var ref mailRef
	if err := json.Unmarshal(payload, &ref); err != nil {
		return err
	}
	err = m.queue.Enqueue(ctx, queue.Job{Type: mailJob, Payload: payload, UniqueKey: ref.ID, MaxAttempts: mailAttempts})
	if errors.Is(err, queue.ErrDuplicateJob) {
		return nil
	}
	return err
}

func (m *mailer) send(ctx context.Context, job queue.Job) error {
	var ref mailRef
	if err := json.Unmarshal(job.Payload, &ref); err != nil {
		return queue.Permanent(err)
	}
	ctx = framework.SetTenantID(ctx, ref.Company)
	emails := m.app.MustCrudHandler("customer_emails")
	row, err := emails.GetOne(ctx, ref.ID, nil)
	if framework.IsNotFound(err) {
		return queue.Permanent(err) // the job was deleted
	}
	if err != nil {
		return err
	}
	if row["status"] == "sent" {
		return nil
	}
	sendErr := m.sender.Send(ctx, email.Email{
		From: m.from, To: []string{fmt.Sprint(row["recipient"])},
		Subject: fmt.Sprint(row["subject"]), TextBody: fmt.Sprint(row["body"]),
	})
	patch := map[string]any{"attempts": job.Attempts, "status": "sent", "sentAt": time.Now().UTC().Format(time.RFC3339), "lastError": ""}
	if sendErr != nil {
		patch = map[string]any{"attempts": job.Attempts, "lastError": "The mail server did not accept the message."}
		if job.Attempts >= mailAttempts {
			patch["status"] = "failed"
		}
	}
	if _, err := emails.UpdateOne(ctx, ref.ID, patch); err != nil {
		err = fmt.Errorf("record email %s: %w", ref.ID, err)
		if sendErr == nil {
			return queue.Permanent(err) // it was sent: never send it twice
		}
		return errors.Join(sendErr, err)
	}
	return sendErr
}
