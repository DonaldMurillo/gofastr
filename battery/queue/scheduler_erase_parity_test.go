package queue

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type eraseParitySite struct {
	register  func(id, user string, base time.Time) error
	tick      func(now time.Time) error
	schedules func() []string
}

func TestSchedulerEraseParity(t *testing.T) {
	base := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	sites := map[string]func(t *testing.T, q *DBQueue) eraseParitySite{
		"memory": func(t *testing.T, q *DBQueue) eraseParitySite {
			s := NewScheduler(q)
			t.Cleanup(func() { _ = s.Close() })
			return eraseParitySite{
				register: func(_, user string, base time.Time) error {
					return s.Every(time.Minute).Job("digest", map[string]string{"to": user}).UserID(user).RegisterAt(base)
				},
				tick: func(now time.Time) error { s.dispatchDue(context.Background(), now); return nil },
				schedules: func() []string {
					s.mu.Lock()
					defer s.mu.Unlock()
					var users []string
					for _, sch := range s.schedules {
						users = append(users, sch.UserID)
					}
					slices.Sort(users)
					return users
				},
			}
		},
		"durable": func(t *testing.T, q *DBQueue) eraseParitySite {
			s, err := NewDurableScheduler(q, DurableSchedulerConfig{OwnerID: "erase-parity"})
			if err != nil {
				t.Fatal(err)
			}
			return eraseParitySite{
				register: func(id, user string, base time.Time) error {
					return s.Every(id, time.Minute).Job("digest", map[string]string{"to": user}).UserID(user).RegisterAt(base)
				},
				tick: func(now time.Time) error { return s.RunOnce(context.Background(), now) },
				schedules: func() []string {
					return sqltest.Column(t, q.db, "SELECT user_id FROM "+q.schedulerSchedulesTable()+" ORDER BY user_id")
				},
			}
		},
	}
	for name, open := range sites {
		t.Run(name, func(t *testing.T) {
			db := openDurableSchedulerDB(t)
			q := newDurableTestQueue(t, db)
			site := open(t, q)
			owners := func() []string {
				return sqltest.Column(t, db, "SELECT user_id FROM "+q.qt()+" ORDER BY user_id")
			}
			for _, user := range []string{"u1", "u2"} {
				if err := site.register("digest-"+user, user, base); err != nil {
					t.Fatal(err)
				}
			}
			if err := site.tick(base.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if got := owners(); !slices.Equal(got, []string{"u1", "u2"}) {
				t.Fatalf("job owners after the first tick = %v, want [u1 u2]", got)
			}
			if _, err := framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), "u1"); err != nil {
				t.Fatal(err)
			}
			if got := owners(); !slices.Equal(got, []string{"u2"}) {
				t.Errorf("job owners after erasing u1 = %v, want [u2]", got)
			}
			if got := site.schedules(); !slices.Equal(got, []string{"u2"}) {
				t.Errorf("schedules after erasing u1 = %v, want [u2]", got)
			}
			if err := site.tick(base.Add(2 * time.Minute)); err != nil {
				t.Fatal(err)
			}
			if got := owners(); slices.Contains(got, "u1") || !slices.Contains(got, "u2") {
				t.Errorf("job owners after the next tick = %v, want u2 only", got)
			}
		})
	}
}
