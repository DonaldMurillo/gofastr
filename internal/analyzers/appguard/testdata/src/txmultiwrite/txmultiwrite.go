package txmultiwrite

import (
	"context"
	"database/sql"
)

func badTransfer(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "UPDATE accounts SET balance = balance - 10 WHERE id = 1"); err != nil {
		return err
	}
	_, err := db.ExecContext(ctx, "UPDATE accounts SET balance = balance + 10 WHERE id = 2") // want "sequential SQL writes on \\*sql.DB"
	return err
}

func goodTransferTx(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE accounts SET balance = balance - 10 WHERE id = 1"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE accounts SET balance = balance + 10 WHERE id = 2"); err != nil {
		return err
	}
	return tx.Commit()
}

func goodDialectBranches(ctx context.Context, db *sql.DB, isPG bool) error {
	if isPG {
		_, err := db.ExecContext(ctx, "UPDATE jobs SET status = 'done' WHERE id = $1", 1)
		return err
	}
	_, err := db.ExecContext(ctx, "UPDATE jobs SET status = 'done' WHERE id = ?", 1)
	return err
}

func goodDDL(db *sql.DB) error {
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS a (id TEXT PRIMARY KEY NOT NULL)"); err != nil {
		return err
	}
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS b (id TEXT PRIMARY KEY NOT NULL)"); err != nil {
		return err
	}
	return nil
}

const insertAuditSQL = "INSERT INTO audit_log(action) VALUES (?)"

func badLoopWrites(ctx context.Context, db *sql.DB, ids []int) error {
	for _, id := range ids {
		if _, err := db.ExecContext(ctx, "DELETE FROM items WHERE id = ?", id); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, insertAuditSQL, id); err != nil { // want "sequential SQL writes on \\*sql.DB"
			return err
		}
	}
	return nil
}

func badElseAndSwitch(ctx context.Context, db *sql.DB, mode int) error {
	if mode == 1 {
		_, _ = db.ExecContext(ctx, "UPDATE jobs SET state = 'a'")
	} else {
		_, _ = db.ExecContext(ctx, "UPDATE jobs SET state = 'b'")
		_, _ = db.ExecContext(ctx, "DELETE FROM temp_jobs") // want "sequential SQL writes on \\*sql.DB"
	}
	switch mode {
	case 2:
		_, _ = db.ExecContext(ctx, "INSERT INTO log VALUES (1)")
		_, _ = db.ExecContext(ctx, "UPDATE log SET n = 2") // want "sequential SQL writes on \\*sql.DB"
	}
	return nil
}

func goodCASFallback(ctx context.Context, db *sql.DB) error {
	res, err := db.ExecContext(ctx, "UPDATE counters SET n = n + 1 WHERE id = 1")
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		return nil
	}
	_, err = db.ExecContext(ctx, "INSERT INTO counters(id, n) VALUES (1, 1)")
	return err
}

func badSelectAndWrite(ctx context.Context, db *sql.DB) error {
	_, _ = db.ExecContext(ctx, "SELECT 1")
	_, _ = db.ExecContext(ctx, "UPDATE a SET x = 1")
	return nil
}

func runClosure(fn func()) { fn() }

func badFuncLit(ctx context.Context, db *sql.DB) func() {
	runClosure(func() {
		_, _ = db.ExecContext(ctx, "UPDATE accounts SET balance = balance - 10 WHERE id = 1")
		_, _ = db.ExecContext(ctx, "UPDATE accounts SET balance = balance + 10 WHERE id = 2") // want "sequential SQL writes on \\*sql.DB"
	})
	return func() {
		_, _ = db.ExecContext(ctx, "INSERT INTO log VALUES (1)")
		_, _ = db.ExecContext(ctx, "DELETE FROM temp_log WHERE id = 1") // want "sequential SQL writes on \\*sql.DB"
	}
}

func goodFuncLitSeparateBoundary(ctx context.Context, db *sql.DB) func() {
	_, _ = db.ExecContext(ctx, "UPDATE accounts SET balance = balance - 10 WHERE id = 1")
	return func() {
		_, _ = db.ExecContext(ctx, "UPDATE accounts SET balance = balance + 10 WHERE id = 2")
	}
}
