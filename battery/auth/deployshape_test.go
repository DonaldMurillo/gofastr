package auth

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

func TestCheckDeployShapeRefusesMemorySessionsOnReplicas(t *testing.T) {
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 1}); len(got) != 0 {
		t.Fatalf("1 replica on memory sessions: %+v", got)
	}
	got := m.CheckDeployShape(framework.DeployShape{Replicas: 3})
	if len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "3 replicas") {
		t.Fatalf("3 replicas on memory sessions, AllowInMemoryStores set: %+v", got)
	}
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 3}); len(got) != 0 {
		t.Fatalf("3 replicas on a durable store: %+v", got)
	}
}

// stubDurableSessions stands for a shared store: any SessionStore that is
// not the in-memory one.
type stubDurableSessions struct{ SessionStore }
