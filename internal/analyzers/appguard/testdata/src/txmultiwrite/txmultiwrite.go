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
	_, err := db.Exec("CREATE TABLE IF NOT EXISTS b (id TEXT PRIMARY KEY NOT NULL)")
	return err
}
