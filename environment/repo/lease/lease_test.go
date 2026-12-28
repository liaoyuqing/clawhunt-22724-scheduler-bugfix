package lease_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
	"schedd/lease"
	"schedd/pgtest"
)

var baseTime = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func setup(t *testing.T, clock schedd.Clock) (*pgxpool.Pool, *lease.Manager) {
	t.Helper()
	pool := pgtest.New(t)
	return pool, lease.NewManager(pool, clock, 30*time.Second)
}

func seedScenario(t *testing.T, pool *pgxpool.Pool, tenantID string, maxConcurrency int, taskID string, maxAttempts int) {
	t.Helper()
	pgtest.SeedTenant(t, pool, tenantID, maxConcurrency)
	pgtest.SeedWorkflow(t, pool, "wf-"+tenantID, tenantID)
	pgtest.SeedTask(t, pool, taskID, "wf-"+tenantID, tenantID, "ready", maxAttempts)
}

func claimOne(t *testing.T, m *lease.Manager, worker string) lease.Claim {
	t.Helper()
	claims, err := m.ClaimNext(context.Background(), worker, 10)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if len(claims) != 1 {
		t.Fatalf("ClaimNext returned %d claims, want 1", len(claims))
	}
	return claims[0]
}

func TestClaimReadyTask(t *testing.T) {
	ctx := context.Background()
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	seedScenario(t, pool, "tenant-c1", 10, "task-c1", 3)
	c := claimOne(t, m, "worker-1")
	if c.TaskID != "task-c1" || c.TenantID != "tenant-c1" || c.Worker != "worker-1" {
		t.Fatalf("unexpected claim identity: %+v", c)
	}
	if !c.ExpiresAt.Equal(baseTime.Add(30 * time.Second)) {
		t.Fatalf("ExpiresAt=%s, want %s", c.ExpiresAt, baseTime.Add(30*time.Second))
	}
	var status, owner string
	if err := pool.QueryRow(ctx, `SELECT status, lease_owner FROM tasks WHERE id = 'task-c1'`).Scan(&status, &owner); err != nil {
		t.Fatalf("read task: %v", err)
	}
	if status != "running" || owner != "worker-1" {
		t.Fatalf("task state status=%s owner=%s, want running/worker-1", status, owner)
	}
}

func TestClaimSetsAttemptsTo1(t *testing.T) {
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	seedScenario(t, pool, "tenant-c2", 10, "task-c2", 3)
	c := claimOne(t, m, "worker-1")
	if c.Attempts != 1 {
		t.Fatalf("claim Attempts=%d, want 1", c.Attempts)
	}
	if got := pgtest.CountInt(t, pool, `SELECT attempts FROM tasks WHERE id = 'task-c2'`); got != 1 {
		t.Fatalf("stored attempts=%d, want 1", got)
	}
}

func TestClaimIncrementsLeaseToken(t *testing.T) {
	ctx := context.Background()
	clk := schedd.NewManualClock(baseTime)
	pool, m := setup(t, clk)
	seedScenario(t, pool, "tenant-c3", 10, "task-c3", 5)
	c1 := claimOne(t, m, "worker-1")
	if c1.Token != 1 {
		t.Fatalf("first token=%d, want 1", c1.Token)
	}
	if err := m.Fail(ctx, "task-c3", c1.Token, "boom"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	clk.Advance(2 * time.Second)
	c2 := claimOne(t, m, "worker-1")
	if c2.Token != 2 || c2.Attempts != 2 {
		t.Fatalf("second claim token=%d attempts=%d, want 2/2", c2.Token, c2.Attempts)
	}
}

func TestClaimEmptyQueueReturnsNoClaims(t *testing.T) {
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	_ = pool
	claims, err := m.ClaimNext(context.Background(), "worker-1", 10)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if len(claims) != 0 {
		t.Fatalf("claims=%d, want 0", len(claims))
	}
}

func TestClaimRespectsLimit(t *testing.T) {
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	pgtest.SeedTenant(t, pool, "tenant-c5", 10)
	pgtest.SeedWorkflow(t, pool, "wf-c5", "tenant-c5")
	for _, id := range []string{"task-c5a", "task-c5b", "task-c5c"} {
		pgtest.SeedTask(t, pool, id, "wf-c5", "tenant-c5", "ready", 3)
	}
	claims, err := m.ClaimNext(context.Background(), "worker-1", 2)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if len(claims) != 2 {
		t.Fatalf("claims=%d, want 2", len(claims))
	}
}

func TestClaimSkipsFutureRetry(t *testing.T) {
	ctx := context.Background()
	clk := schedd.NewManualClock(baseTime)
	pool, m := setup(t, clk)
	seedScenario(t, pool, "tenant-c6", 10, "task-c6", 3)
	pgtest.Exec(t, pool, `UPDATE tasks SET status = 'retrying', next_attempt_at = $1 WHERE id = 'task-c6'`, baseTime.Add(60*time.Second))
	claims, err := m.ClaimNext(ctx, "worker-1", 10)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if len(claims) != 0 {
		t.Fatalf("future retry claimed early: %d claims", len(claims))
	}
	clk.Advance(61 * time.Second)
	if got := len(claimOrNil(t, m, "worker-1")); got != 1 {
		t.Fatalf("claims after due time=%d, want 1", got)
	}
}

func claimOrNil(t *testing.T, m *lease.Manager, worker string) []lease.Claim {
	t.Helper()
	claims, err := m.ClaimNext(context.Background(), worker, 10)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	return claims
}

func TestClaimPendingTaskNotClaimed(t *testing.T) {
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	pgtest.SeedTenant(t, pool, "tenant-c7", 10)
	pgtest.SeedWorkflow(t, pool, "wf-c7", "tenant-c7")
	pgtest.SeedTask(t, pool, "task-c7", "wf-c7", "tenant-c7", "pending", 3)
	claims, err := m.ClaimNext(context.Background(), "worker-1", 10)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if len(claims) != 0 {
		t.Fatalf("pending task claimed: %d claims", len(claims))
	}
}

func TestRenewExtendsExpiryByTTL(t *testing.T) {
	ctx := context.Background()
	clk := schedd.NewManualClock(baseTime)
	pool, m := setup(t, clk)
	seedScenario(t, pool, "tenant-c8", 10, "task-c8", 3)
	c := claimOne(t, m, "worker-1")
	clk.Advance(5 * time.Second)
	expires, err := m.Renew(ctx, "task-c8", c.Token)
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if !expires.Equal(baseTime.Add(35 * time.Second)) {
		t.Fatalf("renewed expiry=%s, want %s", expires, baseTime.Add(35*time.Second))
	}
	var stored time.Time
	if err := pool.QueryRow(ctx, `SELECT lease_expires_at FROM tasks WHERE id = 'task-c8'`).Scan(&stored); err != nil {
		t.Fatalf("read lease_expires_at: %v", err)
	}
	if !stored.Equal(expires) {
		t.Fatalf("stored expiry=%s, want %s", stored, expires)
	}
}

func TestRenewReturnsNewExpiry(t *testing.T) {
	ctx := context.Background()
	clk := schedd.NewManualClock(baseTime)
	pool, m := setup(t, clk)
	seedScenario(t, pool, "tenant-c9", 10, "task-c9", 3)
	c := claimOne(t, m, "worker-1")
	clk.Advance(10 * time.Second)
	expires, err := m.Renew(ctx, "task-c9", c.Token)
	if err != nil {
		t.Fatalf("Renew: %v", err)
	}
	if expires.Equal(c.ExpiresAt) {
		t.Fatalf("renewal did not move expiry: %s", expires)
	}
	if want := baseTime.Add(40 * time.Second); !expires.Equal(want) {
		t.Fatalf("renewed expiry=%s, want %s", expires, want)
	}
}

func TestCompleteMarksSucceededAndReleasesQuota(t *testing.T) {
	ctx := context.Background()
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	seedScenario(t, pool, "tenant-c10", 1, "task-c10", 3)
	c := claimOne(t, m, "worker-1")
	if got := pgtest.CountInt(t, pool, `SELECT in_use FROM tenants WHERE id = 'tenant-c10'`); got != 1 {
		t.Fatalf("in_use after claim=%d, want 1", got)
	}
	if err := m.Complete(ctx, "task-c10", c.Token); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got := pgtest.CountInt(t, pool, `SELECT count(*) FROM tasks WHERE id = 'task-c10' AND status = 'succeeded' AND lease_owner IS NULL`); got != 1 {
		t.Fatalf("task not marked succeeded with cleared owner")
	}
	if got := pgtest.CountInt(t, pool, `SELECT in_use FROM tenants WHERE id = 'tenant-c10'`); got != 0 {
		t.Fatalf("in_use after complete=%d, want 0", got)
	}
}

func TestRecordEffectStoresRow(t *testing.T) {
	ctx := context.Background()
	pool, m := setup(t, schedd.NewManualClock(baseTime))
	seedScenario(t, pool, "tenant-c11", 10, "task-c11", 3)
	c := claimOne(t, m, "worker-1")
	if err := m.RecordEffect(ctx, "task-c11", c.Token, "effect-1"); err != nil {
		t.Fatalf("RecordEffect: %v", err)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM task_runs WHERE task_id = 'task-c11'`); n != 1 {
		t.Fatalf("task_runs=%d, want 1", n)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM task_runs WHERE task_id = 'task-c11' AND attempt = 1 AND lease_token = 1 AND effect_key = 'effect-1'`); n != 1 {
		t.Fatalf("stored effect row does not match claim attempt/token")
	}
}

func TestFailSmallAttemptSchedulesRetry(t *testing.T) {
	ctx := context.Background()
	clk := schedd.NewManualClock(time.Now())
	pool, m := setup(t, clk)
	seedScenario(t, pool, "tenant-c12", 10, "task-c12", 5)
	c := claimOne(t, m, "worker-1")
	if err := m.Fail(ctx, "task-c12", c.Token, "boom"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	var status string
	var attempts int
	var next time.Time
	var owner *string
	if err := pool.QueryRow(ctx, `SELECT status, attempts, next_attempt_at, lease_owner FROM tasks WHERE id = 'task-c12'`).Scan(&status, &attempts, &next, &owner); err != nil {
		t.Fatalf("read task: %v", err)
	}
	if status != "retrying" || attempts != 1 || owner != nil {
		t.Fatalf("after first failure status=%s attempts=%d owner=%v, want retrying/1/nil", status, attempts, owner)
	}
	if !next.After(clk.Now()) {
		t.Fatalf("next_attempt_at=%s is not after now=%s", next, clk.Now())
	}
	clk.Set(next)
	c2 := claimOne(t, m, "worker-1")
	if c2.Token != c.Token+1 || c2.Attempts != 2 {
		t.Fatalf("retry claim token=%d attempts=%d, want %d/2", c2.Token, c2.Attempts, c.Token+1)
	}
}

var _ = errors.Is
