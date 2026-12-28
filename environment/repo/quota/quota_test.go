package quota_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"schedd/pgtest"
	"schedd/quota"
)

func acquire(t *testing.T, pool *pgxpool.Pool, tenantID string) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	ok, err := quota.AcquireTx(ctx, tx, tenantID)
	if err != nil {
		t.Fatalf("AcquireTx(%s): %v", tenantID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return ok
}

func release(t *testing.T, pool *pgxpool.Pool, tenantID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := quota.ReleaseTx(ctx, tx, tenantID); err != nil {
		t.Fatalf("ReleaseTx(%s): %v", tenantID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func inUse(t *testing.T, pool *pgxpool.Pool, tenantID string) int {
	t.Helper()
	n, err := quota.InUse(context.Background(), pool, tenantID)
	if err != nil {
		t.Fatalf("InUse(%s): %v", tenantID, err)
	}
	return n
}

func TestAcquireIncrementsInUse(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 3)
	if !acquire(t, pool, "tenant-a") {
		t.Fatal("first acquire must succeed")
	}
	if got := inUse(t, pool, "tenant-a"); got != 1 {
		t.Fatalf("in_use=%d, want 1", got)
	}
}

func TestAcquireStopsAtMaxConcurrency(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 2)
	if !acquire(t, pool, "tenant-a") || !acquire(t, pool, "tenant-a") {
		t.Fatal("first two acquires must succeed")
	}
	if acquire(t, pool, "tenant-a") {
		t.Fatal("third acquire must be refused at max_concurrency=2")
	}
	if got := inUse(t, pool, "tenant-a"); got != 2 {
		t.Fatalf("in_use=%d, want 2", got)
	}
}

func TestReleaseDecrementsInUse(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 2)
	acquire(t, pool, "tenant-a")
	acquire(t, pool, "tenant-a")
	release(t, pool, "tenant-a")
	if got := inUse(t, pool, "tenant-a"); got != 1 {
		t.Fatalf("in_use=%d, want 1", got)
	}
}

func TestReleaseNeverGoesNegative(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 1)
	release(t, pool, "tenant-a")
	if got := inUse(t, pool, "tenant-a"); got != 0 {
		t.Fatalf("in_use=%d, want 0 after releasing an idle tenant", got)
	}
}

func TestInUseReportsCurrentValue(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 5)
	acquire(t, pool, "tenant-a")
	acquire(t, pool, "tenant-a")
	if got := inUse(t, pool, "tenant-a"); got != 2 {
		t.Fatalf("in_use=%d, want 2", got)
	}
}

func TestAcquireMultipleTenantsIndependent(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 1)
	pgtest.SeedTenant(t, pool, "tenant-b", 1)
	if !acquire(t, pool, "tenant-a") {
		t.Fatal("tenant-a first acquire must succeed")
	}
	if acquire(t, pool, "tenant-a") {
		t.Fatal("tenant-a second acquire must be refused")
	}
	if !acquire(t, pool, "tenant-b") {
		t.Fatal("tenant-b acquire must not be affected by tenant-a")
	}
	if inUse(t, pool, "tenant-a") != 1 || inUse(t, pool, "tenant-b") != 1 {
		t.Fatal("per-tenant counters must stay independent")
	}
}

func TestAcquireReleaseCycleReturnsToZero(t *testing.T) {
	pool := pgtest.New(t)
	pgtest.SeedTenant(t, pool, "tenant-a", 1)
	for i := 0; i < 3; i++ {
		if !acquire(t, pool, "tenant-a") {
			t.Fatalf("cycle %d: acquire failed", i)
		}
		release(t, pool, "tenant-a")
	}
	if got := inUse(t, pool, "tenant-a"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := quota.CheckInvariantTx(ctx, tx, "tenant-a"); err != nil {
		t.Fatalf("invariant check: %v", err)
	}
}

func TestAcquireUnknownTenantFails(t *testing.T) {
	pool := pgtest.New(t)
	if acquire(t, pool, "tenant-missing") {
		t.Fatal("acquire for unknown tenant must return false")
	}
}
