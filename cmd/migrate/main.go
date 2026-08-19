// Command migrate applies forward-only SQL migrations ([A5 §migrations]).
//
// Plain SQL, applied in lexical filename order, each recorded in
// schema_migrations so a re-run is a no-op. Runs under the airuntime_migrate
// role (BYPASSRLS) — the only context permitted to run DDL. Expand/contract is
// a convention enforced in review, not by this runner: it simply applies files.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

func main() {
	dir := envOr("MIGRATIONS_DIR", "migrations")
	dsn := os.Getenv("MIGRATE_DATABASE_URL")
	if dsn == "" {
		log.Fatal("MIGRATE_DATABASE_URL is required (use the airuntime_migrate role)")
	}
	if err := run(context.Background(), dsn, dir); err != nil {
		log.Fatalf("migrate: %v", err)
	}
}

func run(ctx context.Context, dsn, dir string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}

	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		return err
	}
	sort.Strings(files)

	for _, f := range files {
		version := strings.TrimSuffix(filepath.Base(f), ".sql")
		var exists bool
		if err := conn.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`, version).Scan(&exists); err != nil {
			return err
		}
		if exists {
			fmt.Printf("skip  %s\n", version)
			continue
		}
		sqlBytes, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES($1)`, version); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		fmt.Printf("apply %s\n", version)
	}
	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
