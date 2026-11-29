package a

import (
	"context"
	"database/sql"
)

// A test may reset a pinned conn and drop the error.
func resetInTest(ctx context.Context, conn *sql.Conn) {
	_, _ = conn.ExecContext(ctx, "RESET ALL")
}
