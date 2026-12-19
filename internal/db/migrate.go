package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationLockAttempts bounds retries of a migration that hit its
// lock_timeout (SQLSTATE 55P03) or a deadlock (40P01).
const migrationLockAttempts = 5

// advisoryLockKey is an arbitrary constant identifying this app's migration lock.
const advisoryLockKey int64 = 0x61692d63686174 // "ai-chat"

type migration struct {
	version string // file name without .sql, e.g. "0001_init"
	sql     string
}

func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	var ms []migration
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		b, err := fs.ReadFile(fsys, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		ms = append(ms, migration{version: strings.TrimSuffix(e.Name(), ".sql"), sql: string(b)})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].version < ms[j].version })
	return ms, nil
}

// Migrate applies pending embedded migrations. A session-level advisory lock
// serialises concurrent instances (e.g. old and new pod during a rollout).
// Each migration runs in its own transaction together with its bookkeeping row.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	ms, err := loadMigrations(migrationsFS)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire connection: %w", err)
	}
	locked := false
	defer func() {
		if !locked {
			conn.Release()
			return
		}
		// Unlock with its own bounded context (ctx may be cancelled). If that
		// fails, the session may still hold the lock: destroy the physical
		// connection instead of returning it to the pool.
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, "SELECT pg_advisory_unlock($1)", advisoryLockKey); err != nil {
			slog.Error("advisory unlock failed; closing connection", "err", err)
			pc := conn.Hijack()
			_ = pc.Close(uctx)
			return
		}
		conn.Release()
	}()

	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", advisoryLockKey); err != nil {
		return fmt.Errorf("advisory lock: %w", err)
	}
	locked = true

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    text        PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return err
	}
	applied, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	done := make(map[string]bool, len(applied))
	for _, v := range applied {
		done[v] = true
	}

	for _, m := range ms {
		if done[m.version] {
			continue
		}
		// A migration may set lock_timeout (ALTER TABLE on a busy table must
		// not queue every other query behind it); on a lock timeout it is
		// retried a few times with a pause.
		var err error
		for attempt := 1; ; attempt++ {
			err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, m.sql); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version) VALUES ($1)", m.version)
				return err
			})
			var pgErr *pgconn.PgError
			// 55P03 lock_not_available (lock_timeout), 40P01 deadlock_detected:
			// the transaction rolled back; try again.
			if err == nil || !errors.As(err, &pgErr) || (pgErr.Code != "55P03" && pgErr.Code != "40P01") || attempt == migrationLockAttempts {
				break
			}
			slog.Warn("migration could not take its locks; retrying", "version", m.version, "attempt", attempt, "code", pgErr.Code)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		if err != nil {
			return fmt.Errorf("apply migration %s: %w", m.version, err)
		}
		slog.Info("applied migration", "version", m.version)
	}
	return nil
}
