package auth

import (
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework"
)

var _ framework.DeployShapeChecker = (*AuthManager)(nil)

// CheckDeployShape refuses the in-memory session store when more than one
// replica serves, even with AllowInMemoryStores, which acknowledges a
// single-node deployment only.
func (m *AuthManager) CheckDeployShape(s framework.DeployShape) []framework.DeployFinding {
	if s.Replicas <= 1 {
		return nil
	}
	if _, ok := m.sessionStore.(*MemorySessionStore); !ok {
		return nil
	}
	return []framework.DeployFinding{{
		Refuse:  true,
		Problem: fmt.Sprintf("auth keeps sessions in memory, so a user signed in on one of the %d replicas is signed out on the others.", s.Replicas),
		Fix:     "Use auth.NewEntitySessionStore(db, \"sessions\") (SetSessionStore), and drop AllowInMemoryStores.",
	}}
}
