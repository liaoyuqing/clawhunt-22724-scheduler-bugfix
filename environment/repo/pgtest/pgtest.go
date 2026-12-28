// Package pgtest provides isolated PostgreSQL schemas for schedd tests.
package pgtest

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
)

var seq atomic.Uint64

// DSN returns the PostgreSQL connection keyword string. SCHEDD_TEST_DSN wins;
// otherwise the standard PG* variables are assembled. The defaults match the
// compose db service (db:5432, user/db schedd, sslmode disable).
func DSN() string {
	if v := os.Getenv("SCHEDD_TEST_DSN"); v != "" {
		return v
	}
	return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		envOr("PGHOST", "db"),
		envOr("PGPORT", "5432"),
		envOr("PGUSER", "schedd"),
		envOr("PGPASSWORD", "schedd"),
		envOr("PGDATABASE", "schedd"),
		envOr("PGSSLMODE", "disable"),
	)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Setup creates a fresh schema, opens a pool pinned to it, applies schema.sql
// and returns a cleanup function that drops the schema.
func Setup(ctx context.Context, dsn string) (*pgxpool.Pool, func(), error) {
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("pgtest: admin connect: %w", err)
	}
	schema := fmt.Sprintf("s_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), seq.Add(1))
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		_ = admin.Close(context.Background())
		return nil, nil, fmt.Errorf("pgtest: create schema: %w", err)
	}
	pool, err := schedd.OpenPool(ctx, dsn, schema)
	if err != nil {
		admin.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE")
		_ = admin.Close(context.Background())
		return nil, nil, err
	}
	if err := schedd.ApplySchema(ctx, pool); err != nil {
		pool.Close()
		admin.Exec(context.Background(), "DROP SCHEMA "+quoted+" CASCADE")
		_ = admin.Close(context.Background())
		return nil, nil, fmt.Errorf("pgtest: apply schema: %w", err)
	}
	cleanup := func() {
		pool.Close()
		ctx2, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = admin.Exec(ctx2, "DROP SCHEMA "+quoted+" CASCADE")
		_ = admin.Close(ctx2)
	}
	return pool, cleanup, nil
}

// New returns a pool on a fresh isolated schema and registers cleanup with t.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, cleanup, err := Setup(ctx, DSN())
	if err != nil {
		t.Fatalf("pgtest.New: %v (set SCHEDD_TEST_DSN or PG* variables)", err)
	}
	t.Cleanup(cleanup)
	return pool
}

// SeedTenant inserts a tenant with the given concurrency limit.
func SeedTenant(t *testing.T, pool *pgxpool.Pool, id string, maxConcurrency int) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO tenants (id, max_concurrency) VALUES ($1, $2)`, id, maxConcurrency)
	if err != nil {
		t.Fatalf("SeedTenant(%s): %v", id, err)
	}
}

// SeedWorkflow inserts a workflow for tenantID.
func SeedWorkflow(t *testing.T, pool *pgxpool.Pool, id, tenantID string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO workflows (id, tenant_id) VALUES ($1, $2)`, id, tenantID)
	if err != nil {
		t.Fatalf("SeedWorkflow(%s): %v", id, err)
	}
}

// SeedTask inserts a task in the given status with maxAttempts.
func SeedTask(t *testing.T, pool *pgxpool.Pool, id, workflowID, tenantID, status string, maxAttempts int) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`INSERT INTO tasks (id, workflow_id, tenant_id, status, max_attempts) VALUES ($1, $2, $3, $4, $5)`,
		id, workflowID, tenantID, status, maxAttempts)
	if err != nil {
		t.Fatalf("SeedTask(%s): %v", id, err)
	}
}

// SeedDep declares that taskID depends on dependsOn.
func SeedDep(t *testing.T, pool *pgxpool.Pool, taskID, dependsOn string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `INSERT INTO task_deps (task_id, depends_on) VALUES ($1, $2)`, taskID, dependsOn)
	if err != nil {
		t.Fatalf("SeedDep(%s -> %s): %v", taskID, dependsOn, err)
	}
}

// Exec runs a statement and fails the test on error.
func Exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("Exec(%s): %v", sql, err)
	}
}

// CountInt runs a query returning one integer.
func CountInt(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("CountInt(%s): %v", sql, err)
	}
	return n
}
