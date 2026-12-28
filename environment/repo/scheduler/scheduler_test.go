package scheduler_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
	"schedd/lease"
	"schedd/pgtest"
	"schedd/quota"
	"schedd/scheduler"
)

var schedBase = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func newEngine(t *testing.T, handler scheduler.Handler) (*pgxpool.Pool, *schedd.ManualClock, *lease.Manager, *scheduler.Engine) {
	t.Helper()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	return pool, clk, m, scheduler.NewEngine(pool, m, clk, handler)
}

func seedReady(t *testing.T, pool *pgxpool.Pool, tenantID string, maxConcurrency int, workflowID, taskID string, maxAttempts int) {
	t.Helper()
	pgtest.SeedTenant(t, pool, tenantID, maxConcurrency)
	pgtest.SeedWorkflow(t, pool, workflowID, tenantID)
	pgtest.SeedTask(t, pool, taskID, workflowID, tenantID, "ready", maxAttempts)
}

func taskStatus(t *testing.T, pool *pgxpool.Pool, taskID string) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM tasks WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("read status(%s): %v", taskID, err)
	}
	return status
}

func quotaInUse(t *testing.T, pool *pgxpool.Pool, tenantID string) int {
	t.Helper()
	n, err := quota.InUse(context.Background(), pool, tenantID)
	if err != nil {
		t.Fatalf("InUse(%s): %v", tenantID, err)
	}
	return n
}

func TestRunOnceExecutesReadyTask(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	seedReady(t, pool, "tenant-r1", 5, "wf-r1", "task-r1", 3)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		if err := m.RecordEffect(ctx, c.TaskID, c.Token, "effect-1"); err != nil {
			t.Errorf("RecordEffect: %v", err)
		}
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-r1"); got != "succeeded" {
		t.Fatalf("status=%s, want succeeded", got)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM task_runs WHERE task_id = 'task-r1'`); n != 1 {
		t.Fatalf("task_runs=%d, want 1", n)
	}
	if got := quotaInUse(t, pool, "tenant-r1"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}

func TestRunOnceReturnsExecutedCount(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-r2", 10)
	pgtest.SeedWorkflow(t, pool, "wf-r2", "tenant-r2")
	for _, id := range []string{"task-r2a", "task-r2b", "task-r2c"} {
		pgtest.SeedTask(t, pool, id, "wf-r2", "tenant-r2", "ready", 3)
	}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 3 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 3/nil", executed, err)
	}
	for _, id := range []string{"task-r2a", "task-r2b", "task-r2c"} {
		if got := taskStatus(t, pool, id); got != "succeeded" {
			t.Fatalf("status(%s)=%s, want succeeded", id, got)
		}
	}
}

func TestRunOnceCallsHandlerWithClaim(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	seedReady(t, pool, "tenant-r3", 5, "wf-r3", "task-r3", 3)
	var got []lease.Claim
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		got = append(got, c)
		return scheduler.OutcomeSucceeded
	})
	if _, err := eng.RunOnce(context.Background(), "worker-1"); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("handler calls=%d, want 1", len(got))
	}
	if got[0].TaskID != "task-r3" || got[0].Worker != "worker-1" || got[0].Attempts != 1 || got[0].Token != 1 {
		t.Fatalf("handler claim=%+v, want task-r3/worker-1/1/1", got[0])
	}
}

func TestRunOnceHandlerSkippedMarksTaskSkipped(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	seedReady(t, pool, "tenant-r4", 5, "wf-r4", "task-r4", 3)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeSkipped
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-r4"); got != "skipped" {
		t.Fatalf("status=%s, want skipped", got)
	}
	if got := quotaInUse(t, pool, "tenant-r4"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}

func TestRunOnceHandlerFailedRetriesThenSucceeds(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	seedReady(t, pool, "tenant-r5", 5, "wf-r5", "task-r5", 3)
	calls := 0
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		calls++
		if calls == 1 {
			return scheduler.OutcomeFailed
		}
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 1: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-r5"); got != "retrying" {
		t.Fatalf("status after failure=%s, want retrying", got)
	}
	clk.Advance(2 * time.Second)
	executed, err = eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 2: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-r5"); got != "succeeded" {
		t.Fatalf("status after retry=%s, want succeeded", got)
	}
	if calls != 2 {
		t.Fatalf("handler calls=%d, want 2", calls)
	}
}

func TestRunOnceDownstreamReadyAfterUpstreamSucceeds(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-r6", 10)
	pgtest.SeedWorkflow(t, pool, "wf-r6", "tenant-r6")
	pgtest.SeedTask(t, pool, "task-r6a", "wf-r6", "tenant-r6", "pending", 3)
	pgtest.SeedTask(t, pool, "task-r6b", "wf-r6", "tenant-r6", "pending", 3)
	pgtest.SeedDep(t, pool, "task-r6b", "task-r6a")
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 1: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-r6a"); got != "succeeded" {
		t.Fatalf("upstream status=%s, want succeeded", got)
	}
	if got := taskStatus(t, pool, "task-r6b"); got != "ready" {
		t.Fatalf("downstream status=%s, want ready", got)
	}
	executed, err = eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 2: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-r6b"); got != "succeeded" {
		t.Fatalf("downstream status=%s, want succeeded", got)
	}
}

func TestRunOnceDoesNotRunPendingTaskWithUnmetDeps(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-r7", 10)
	pgtest.SeedWorkflow(t, pool, "wf-r7", "tenant-r7")
	pgtest.SeedTask(t, pool, "task-r7a", "wf-r7", "tenant-r7", "failed", 1)
	pgtest.SeedTask(t, pool, "task-r7b", "wf-r7", "tenant-r7", "pending", 3)
	pgtest.SeedDep(t, pool, "task-r7b", "task-r7a")
	calls := 0
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		calls++
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 0 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 0/nil", executed, err)
	}
	if calls != 0 {
		t.Fatalf("handler called %d times for a task with unmet deps", calls)
	}
}

func TestRunOnceEmptyQueueReturnsZero(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	eng := scheduler.NewEngine(pool, m, clk, nil)
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 0 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 0/nil", executed, err)
	}
}

func TestRunOnceTenantQuotaEnforced(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-r9", 1)
	pgtest.SeedWorkflow(t, pool, "wf-r9a", "tenant-r9")
	pgtest.SeedTask(t, pool, "task-r9a", "wf-r9a", "tenant-r9", "ready", 3)
	pgtest.SeedWorkflow(t, pool, "wf-r9b", "tenant-r9")
	pgtest.SeedTask(t, pool, "task-r9b", "wf-r9b", "tenant-r9", "ready", 3)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 1: executed=%d err=%v, want 1/nil (tenant max_concurrency=1)", executed, err)
	}
	executed, err = eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 2: executed=%d err=%v, want 1/nil", executed, err)
	}
	for _, id := range []string{"task-r9a", "task-r9b"} {
		if got := taskStatus(t, pool, id); got != "succeeded" {
			t.Fatalf("status(%s)=%s, want succeeded", id, got)
		}
	}
	if got := quotaInUse(t, pool, "tenant-r9"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}

func TestRunOnceSkipsTaskWithExhaustedQuota(t *testing.T) {
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(schedBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	seedReady(t, pool, "tenant-r10", 1, "wf-r10", "task-r10", 3)
	pgtest.Exec(t, pool, `UPDATE tenants SET in_use = 1 WHERE id = 'tenant-r10'`)
	calls := 0
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		calls++
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(context.Background(), "worker-1")
	if err != nil || executed != 0 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 0/nil", executed, err)
	}
	if calls != 0 {
		t.Fatalf("handler called %d times with no free slot", calls)
	}
	if got := taskStatus(t, pool, "task-r10"); got != "ready" {
		t.Fatalf("status=%s, want ready (deferred, not lost)", got)
	}
}
