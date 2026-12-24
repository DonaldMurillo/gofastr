package entities

import (
	"context"
	"database/sql"
	"errors"

	"github.com/DonaldMurillo/gofastr/battery/email"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"

	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/orderactions"
)

type jobs struct{ *queue.DBQueue }

func (q jobs) Put(ctx context.Context, tx *sql.Tx, j needs.Queued) error {
	err := q.EnqueueTx(ctx, tx, queue.Job{Type: j.Name, Payload: j.Payload, UniqueKey: j.Key, UserID: j.Caller})
	if errors.Is(err, queue.ErrDuplicateJob) {
		return nil
	}
	return err
}

func (q jobs) Run(name string, fn func(context.Context, []byte) error) {
	q.RegisterHandler(name, func(ctx context.Context, j queue.Job) error { return fn(ctx, j.Payload) })
}

func wireMail(app *framework.App) {
	q, err := queue.NewDBQueue(app.DB)
	if err != nil {
		panic("entities: the queue for order mail: " + err.Error())
	}
	app.AddQueue(q)
	Needs.UseQueue(jobs{q})
	mailer := email.NewLogSender()
	Needs.Sender("email", func(ctx context.Context, m orderactions.Mail) error {
		return mailer.Send(ctx, email.Email{From: "orders@shop.example", To: []string{m.To}, Subject: m.Subject, TextBody: m.Text})
	})
}
