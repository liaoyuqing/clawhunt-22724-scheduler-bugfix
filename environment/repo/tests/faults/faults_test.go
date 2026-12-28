// Package faults_test contains the nine failing fault-reproduction tests for
// schedd. Run them with: go test ./tests/faults -v
package faults_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
	"schedd/lease"
	"schedd/pgtest"
	"schedd/quota"
	"schedd/retry"
	"schedd/scheduler"
)

var faultClock = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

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

// Symptom: one task produced two effect rows after a slow worker's lease had
// already expired and the task was picked up by another worker.
func TestFault01LeaseDoubleRunDuplicateEffects(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-dup", 5)
	pgtest.SeedWorkflow(t, pool, "wf-dup", "tenant-dup")
	pgtest.SeedTask(t, pool, "task-dup", "wf-dup", "tenant-dup", "ready", 3)

	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Advance(31 * time.Second)
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil || len(second) != 1 {
		t.Fatalf("reclaim after lease expiry: claims=%d err=%v, want 1/nil", len(second), err)
	}
	if err := m.RecordEffect(ctx, "task-dup", second[0].Token, "effect-dup"); err != nil {
		t.Fatalf("current lease holder could not record effect: %v", err)
	}
	err = m.RecordEffect(ctx, "task-dup", first[0].Token, "effect-dup")
	if !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale worker effect: err=%v, want ErrStaleLease", err)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM task_runs WHERE task_id = 'task-dup'`); n != 1 {
		t.Fatalf("duplicate side effects: task_runs=%d, want 1", n)
	}
}

// Symptom: after another worker took over an expired lease, calls made with
// the old lease identity were still accepted and changed task state.
func TestFault02StaleLeaseFinalizesTask(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-stale", 10)
	pgtest.SeedWorkflow(t, pool, "wf-stale", "tenant-stale")
	for _, id := range []string{"task-renew", "task-complete", "task-fail"} {
		pgtest.SeedTask(t, pool, id, "wf-stale", "tenant-stale", "ready", 3)
	}
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 3 {
		t.Fatalf("first claim: claims=%d err=%v, want 3/nil", len(first), err)
	}
	tokens := map[string]int64{}
	for _, c := range first {
		tokens[c.TaskID] = c.Token
	}
	clk.Advance(31 * time.Second)
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil || len(second) != 3 {
		t.Fatalf("reclaim: claims=%d err=%v, want 3/nil", len(second), err)
	}
	if _, err := m.Renew(ctx, "task-renew", tokens["task-renew"]); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale renew: err=%v, want ErrStaleLease", err)
	}
	if err := m.Complete(ctx, "task-complete", tokens["task-complete"]); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale complete: err=%v, want ErrStaleLease", err)
	}
	if err := m.Fail(ctx, "task-fail", tokens["task-fail"], "stale"); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale fail: err=%v, want ErrStaleLease", err)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM tasks WHERE status = 'running' AND lease_owner = 'worker-2'`); n != 3 {
		t.Fatalf("tasks still running under the current owner=%d, want 3", n)
	}
}

// Symptom: a running task whose lease expired exactly at the scheduler clock
// was invisible to later claim calls and stayed running with no owner active.
func TestFault03LeaseExpiryBoundaryReclaim(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-bnd", 1)
	pgtest.SeedWorkflow(t, pool, "wf-bnd", "tenant-bnd")
	pgtest.SeedTask(t, pool, "task-bnd", "wf-bnd", "tenant-bnd", "ready", 3)
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Set(faultClock.Add(30 * time.Second))
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil {
		t.Fatalf("reclaim at exact expiry: %v", err)
	}
	if len(second) != 1 || second[0].Attempts != 2 || second[0].Token != first[0].Token+1 || second[0].Worker != "worker-2" {
		t.Fatalf("expired lease at exact boundary not reclaimed: claims=%+v", second)
	}
	if got := quotaInUse(t, pool, "tenant-bnd"); got != 1 {
		t.Fatalf("in_use=%d after boundary reclaim, want 1", got)
	}
}

// Symptom: when an upstream task ended as skipped, its downstream tasks were
// executed anyway instead of being skipped with it.
func TestFault04SkippedUpstreamRunsDownstream(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-dag", 10)
	pgtest.SeedWorkflow(t, pool, "wf-dag", "tenant-dag")
	pgtest.SeedTask(t, pool, "task-skip", "wf-dag", "tenant-dag", "pending", 1)
	pgtest.SeedTask(t, pool, "task-mid", "wf-dag", "tenant-dag", "pending", 1)
	pgtest.SeedTask(t, pool, "task-tail", "wf-dag", "tenant-dag", "pending", 1)
	pgtest.SeedDep(t, pool, "task-mid", "task-skip")
	pgtest.SeedDep(t, pool, "task-tail", "task-mid")
	executed := map[string]int{}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		executed[c.TaskID]++
		if c.TaskID == "task-skip" {
			return scheduler.OutcomeSkipped
		}
		return scheduler.OutcomeSucceeded
	})
	for i := 0; i < 5; i++ {
		if _, err := eng.RunOnce(ctx, "worker-1"); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
	}
	if executed["task-skip"] != 1 {
		t.Fatalf("skipped task executions=%d, want 1", executed["task-skip"])
	}
	if executed["task-mid"] != 0 || executed["task-tail"] != 0 {
		t.Fatalf("downstream of skipped task executed: mid=%d tail=%d, want 0/0", executed["task-mid"], executed["task-tail"])
	}
	if got := taskStatus(t, pool, "task-mid"); got != "skipped" {
		t.Fatalf("status(task-mid)=%s, want skipped", got)
	}
	if got := taskStatus(t, pool, "task-tail"); got != "skipped" {
		t.Fatalf("status(task-tail)=%s, want skipped", got)
	}
}

// Symptom: when an upstream task failed terminally, downstream tasks never
// reached a terminal state and the workflow hung.
func TestFault05FailedUpstreamStuckDownstream(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-faildag", 10)
	pgtest.SeedWorkflow(t, pool, "wf-faildag", "tenant-faildag")
	pgtest.SeedTask(t, pool, "task-fail", "wf-faildag", "tenant-faildag", "pending", 1)
	pgtest.SeedTask(t, pool, "task-child", "wf-faildag", "tenant-faildag", "pending", 1)
	pgtest.SeedTask(t, pool, "task-grandchild", "wf-faildag", "tenant-faildag", "pending", 1)
	pgtest.SeedDep(t, pool, "task-child", "task-fail")
	pgtest.SeedDep(t, pool, "task-grandchild", "task-child")
	executed := map[string]int{}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		executed[c.TaskID]++
		if c.TaskID == "task-fail" {
			return scheduler.OutcomeFailed
		}
		return scheduler.OutcomeSucceeded
	})
	for i := 0; i < 4; i++ {
		if _, err := eng.RunOnce(ctx, "worker-1"); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
	}
	if executed["task-fail"] != 1 {
		t.Fatalf("failed task executions=%d, want 1", executed["task-fail"])
	}
	if executed["task-child"] != 0 || executed["task-grandchild"] != 0 {
		t.Fatalf("downstream of failed task executed: child=%d grandchild=%d, want 0/0", executed["task-child"], executed["task-grandchild"])
	}
	if got := taskStatus(t, pool, "task-fail"); got != "failed" {
		t.Fatalf("status(task-fail)=%s, want failed", got)
	}
	if got := taskStatus(t, pool, "task-child"); got != "skipped" {
		t.Fatalf("status(task-child)=%s, want skipped", got)
	}
	if got := taskStatus(t, pool, "task-grandchild"); got != "skipped" {
		t.Fatalf("status(task-grandchild)=%s, want skipped", got)
	}
}

// Symptom: retries at high attempt counts were scheduled with a negative or
// zero delay, producing an immediate retry storm.
func TestFault06BackoffOverflowRetryStorm(t *testing.T) {
	cases := []int{1, 2, 3, 12, 13, 31, 32, 33, 64, 1000}
	prev := time.Duration(-1)
	for _, a := range cases {
		d := retry.Backoff(a)
		if d <= 0 {
			t.Fatalf("attempt %d: delay=%s, want positive", a, d)
		}
		if d > retry.MaxDelay {
			t.Fatalf("attempt %d: delay=%s exceeds MaxDelay=%s", a, d, retry.MaxDelay)
		}
		if d < prev {
			t.Fatalf("attempt %d: delay=%s decreased from %s", a, d, prev)
		}
		prev = d
	}
	if d := retry.Backoff(32); d != retry.MaxDelay {
		t.Fatalf("attempt 32: delay=%s, want capped %s", d, retry.MaxDelay)
	}
	if d := retry.Backoff(64); d != retry.MaxDelay {
		t.Fatalf("attempt 64: delay=%s, want capped %s", d, retry.MaxDelay)
	}
}

// Symptom: with a scheduler clock ahead of the host wall clock, a failed
// attempt's next_attempt_at landed in the past relative to the scheduler.
func TestFault07RetryUsesInjectedClock(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-clk", 5)
	pgtest.SeedWorkflow(t, pool, "wf-clk", "tenant-clk")
	pgtest.SeedTask(t, pool, "task-clk", "wf-clk", "tenant-clk", "ready", 5)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeFailed
	})
	executed, err := eng.RunOnce(ctx, "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("RunOnce: executed=%d err=%v, want 1/nil", executed, err)
	}
	var next time.Time
	if err := pool.QueryRow(ctx, `SELECT next_attempt_at FROM tasks WHERE id = 'task-clk'`).Scan(&next); err != nil {
		t.Fatalf("read next_attempt_at: %v", err)
	}
	if !next.After(clk.Now()) {
		t.Fatalf("next_attempt_at=%s is not after scheduler now=%s", next.UTC().Format(time.RFC3339), clk.Now().UTC().Format(time.RFC3339))
	}
	if want := clk.Now().Add(retry.Backoff(1)); !next.Equal(want) {
		t.Fatalf("next_attempt_at=%s, want now+backoff(1)=%s", next.UTC().Format(time.RFC3339), want.UTC().Format(time.RFC3339))
	}
}

// Symptom: a tenant with one concurrency slot stayed saturated after a task
// failed, so the retry and any other task could never be dispatched.
func TestFault08FailureLeaksQuotaStarvesRetry(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-q", 1)
	pgtest.SeedWorkflow(t, pool, "wf-q", "tenant-q")
	pgtest.SeedTask(t, pool, "task-q", "wf-q", "tenant-q", "ready", 3)
	calls := 0
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		calls++
		if calls == 1 {
			return scheduler.OutcomeFailed
		}
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(ctx, "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 1: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := quotaInUse(t, pool, "tenant-q"); got != 0 {
		t.Fatalf("in_use after failed attempt=%d, want 0", got)
	}
	var next time.Time
	if err := pool.QueryRow(ctx, `SELECT next_attempt_at FROM tasks WHERE id = 'task-q'`).Scan(&next); err != nil {
		t.Fatalf("read next_attempt_at: %v", err)
	}
	clk.Set(next.Add(time.Second))
	executed, err = eng.RunOnce(ctx, "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick 2 (retry): executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := taskStatus(t, pool, "task-q"); got != "succeeded" {
		t.Fatalf("status=%s, want succeeded", got)
	}
	if calls != 2 {
		t.Fatalf("handler calls=%d, want 2", calls)
	}
}

// Symptom: a tenant with one concurrency slot could not reclaim a task whose
// lease had expired; the task stayed running forever while the slot stayed used.
func TestFault09ExpiredLeaseLeaksQuota(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(faultClock)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-exp", 1)
	pgtest.SeedWorkflow(t, pool, "wf-exp", "tenant-exp")
	pgtest.SeedTask(t, pool, "task-exp", "wf-exp", "tenant-exp", "ready", 3)
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Advance(31 * time.Second)
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil {
		t.Fatalf("reclaim expired lease: %v", err)
	}
	if len(second) != 1 {
		t.Fatalf("expired lease could not be reclaimed: claims=%d, tenant quota still held", len(second))
	}
	if second[0].Attempts != 2 || second[0].Token != first[0].Token+1 {
		t.Fatalf("reclaim claim attempts=%d token=%d, want 2/%d", second[0].Attempts, second[0].Token, first[0].Token+1)
	}
	if got := quotaInUse(t, pool, "tenant-exp"); got != 1 {
		t.Fatalf("in_use after reclaim=%d, want 1", got)
	}
	if err := m.Complete(ctx, "task-exp", second[0].Token); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got := quotaInUse(t, pool, "tenant-exp"); got != 0 {
		t.Fatalf("in_use after complete=%d, want 0", got)
	}
}
