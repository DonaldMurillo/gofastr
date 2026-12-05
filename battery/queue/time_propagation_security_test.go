package queue

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestQueueReadsPropagateInvalidTime(t *testing.T) {
	db := sqltest.OpenMemory(t)
	q, err := NewDBQueue(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(context.Background(), Job{ID: "bad-time", Type: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE " + q.qt() + " SET created_at='not-a-time' WHERE id='bad-time'"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.ListJobs(context.Background(), "", 10, 0); err == nil {
		t.Fatal("ListJobs hid malformed created_at")
	}
}
