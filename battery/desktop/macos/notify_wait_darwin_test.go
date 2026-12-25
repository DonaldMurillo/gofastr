//go:build darwin && (arm64 || amd64) && !desktop_e2e

package macos

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

// The tests run on synctest's clock, so nobody waits for the minutes in them.

func notifyWaitShell() *darwinShell {
	s := New().(*darwinShell)
	s.authRes = make(chan notifyResult, 1)
	return s
}

func answerAfter(s *darwinShell, d time.Duration) func() error {
	return func() error {
		go func() {
			time.Sleep(d)
			s.authRes <- notifyResult{granted: true}
		}()
		return nil
	}
}

func neverAnswered() error { return nil }

func TestNotificationPermissionWaitsForThePerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := notifyWaitShell()
		ctx, stop := waitForPerson(t.Context())
		defer stop()
		if granted, err := s.authorizeNotifications(ctx, answerAfter(s, 9*time.Minute)); !granted || err != nil {
			t.Fatalf("an Allow after nine minutes gave %v, %v", granted, err)
		}
	})
}

func TestNotificationPermissionWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := notifyWaitShell()
		asked, stop := waitForPerson(t.Context())
		defer stop()
		began := time.Now()
		if _, err := s.authorizeNotifications(asked, neverAnswered); err != errPermissionUnanswered || time.Since(began) != modalTimeout {
			t.Fatalf("a question nobody answers ended with %v after %v", err, time.Since(began))
		}

		gone, leave := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, leave)
		ctx, stop := waitForPerson(gone)
		defer stop()
		began = time.Now()
		if _, err := s.authorizeNotifications(ctx, neverAnswered); !errors.Is(err, desktop.ErrCancelled) || time.Since(began) != time.Second {
			t.Fatalf("a cancelled caller got %v after %v", err, time.Since(began))
		}
	})
}

func TestNotificationsWaitTheirTurnUntilCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := notifyWaitShell()
		if err := s.takeNotifyTurn(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := s.takeNotifyTurn(ctx); !errors.Is(err, desktop.ErrCancelled) {
			t.Fatalf("a caller behind an open question got %v, want cancelled", err)
		}
		s.endNotifyTurn()
		if err := s.takeNotifyTurn(t.Context()); err != nil {
			t.Fatalf("the turn did not come back: %v", err)
		}
	})
}
