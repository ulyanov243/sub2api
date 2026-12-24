package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"
)

const (
	schemaMigrationsTable = `
CREATE TABLE IF NOT EXISTS plus_schema_migrations (
	filename   TEXT PRIMARY KEY,
	checksum   TEXT NOT NULL,
	applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);`

	// This lock ID is owned by plus and intentionally differs from the
	// distribution site's migration lock.
	advisoryLockID int64 = -583913740162847201
)

// Apply runs the plus-owned migration chain. It does not inspect or modify the
// distribution site's schema_migrations table.
func Apply(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("nil database")
	}
	return applyFS(ctx, db, FS)
}

// ApplyMihomo applies only the mihomo-owned plus migrations. It is kept
// separate from audit so an audit schema problem cannot affect the gateway or
// the mihomo management module.
func ApplyMihomo(ctx context.Context, db *sql.DB) error {
	return applyNamed(ctx, db, []string{"001_mihomo_plus.sql"})
}

// ApplyAudit applies only the audit-owned plus migrations. Callers should
// invoke this only when the audit module is enabled.
func ApplyAudit(ctx context.Context, db *sql.DB) error {
	return applyNamed(ctx, db, []string{"002_audit.sql"})
}

func applyFS(ctx context.Context, db *sql.DB, migrationsFS fs.FS) error {
	files, err := fs.Glob(migrationsFS, "*.sql")
	if err != nil {
		return fmt.Errorf("list plus migrations: %w", err)
	}
	sort.Strings(files)
	return applyFiles(ctx, db, migrationsFS, files)
}

func applyNamed(ctx context.Context, db *sql.DB, names []string) error {
	if db == nil {
		return errors.New("nil database")
	}
	return applyFiles(ctx, db, FS, names)
}

func applyFiles(ctx context.Context, db *sql.DB, migrationsFS fs.FS, files []string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire plus migration connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", advisoryLockID); err != nil {
		return fmt.Errorf("acquire plus migration lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", advisoryLockID)
	}()

	if _, err := conn.ExecContext(ctx, schemaMigrationsTable); err != nil {
		return fmt.Errorf("create plus_schema_migrations: %w", err)
	}

	for _, filename := range files {
		content, err := fs.ReadFile(migrationsFS, filename)
		if err != nil {
			return fmt.Errorf("read plus migration %s: %w", filename, err)
		}
		checksum := checksum(content)

		var storedChecksum string
		err = conn.QueryRowContext(ctx,
			"SELECT checksum FROM plus_schema_migrations WHERE filename = $1",
			filename,
		).Scan(&storedChecksum)
		switch {
		case err == nil:
			if storedChecksum != checksum {
				return fmt.Errorf("plus migration checksum mismatch for %s", filename)
			}
			continue
		case errors.Is(err, sql.ErrNoRows):
		default:
			return fmt.Errorf("read plus migration state for %s: %w", filename, err)
		}

		if err := applyOne(ctx, conn, filename, content, checksum); err != nil {
			return err
		}
	}
	return nil
}

func applyOne(ctx context.Context, conn *sql.Conn, filename string, content []byte, checksumValue string) error {
	if conn == nil {
		return errors.New("nil migration connection")
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin plus migration %s: %w", filename, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, string(content)); err != nil {
		return fmt.Errorf("execute plus migration %s: %w", filename, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO plus_schema_migrations (filename, checksum) VALUES ($1, $2)",
		filename, checksumValue,
	); err != nil {
		return fmt.Errorf("record plus migration %s: %w", filename, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit plus migration %s: %w", filename, err)
	}
	return nil
}

func checksum(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// MigrationNames returns the embedded plus migration names in execution order.
// It is useful for diagnostics and tests without exposing the embedded FS.
func MigrationNames() ([]string, error) {
	entries, err := fs.ReadDir(FS, ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}
