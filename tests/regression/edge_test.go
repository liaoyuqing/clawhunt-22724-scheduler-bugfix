// Package regression_test is the hidden verifier suite for schedd. It is
// copied into the candidate workspace only at grading time.
package regression_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

var hiddenBase = time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)

func hiddenStatus(t *testing.T, pool *pgxpool.Pool, taskID string) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM tasks WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("read status(%s): %v", taskID, err)
	}
	return status
}

func hiddenInUse(t *testing.T, pool *pgxpool.Pool, tenantID string) int {
	t.Helper()
	n, err := quota.InUse(context.Background(), pool, tenantID)
	if err != nil {
		t.Fatalf("InUse(%s): %v", tenantID, err)
	}
	return n
}

func TestHidden01ConcurrentClaimHasOneWinner(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(hiddenBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-h1", 10)
	pgtest.SeedWorkflow(t, pool, "wf-h1", "tenant-h1")
	pgtest.SeedTask(t, pool, "task-h1", "wf-h1", "tenant-h1", "ready", 3)
	for round := 0; round < 3; round++ {
		pgtest.Exec(t, pool, `UPDATE tasks SET status='ready', lease_owner=NULL, lease_expires_at=NULL, lease_token=0, attempts=0, next_attempt_at=NULL WHERE id='task-h1'`)
		pgtest.Exec(t, pool, `UPDATE tenants SET in_use=0 WHERE id='tenant-h1'`)
		const workers = 10
		start := make(chan struct{})
		var wg sync.WaitGroup
		counts := make([]int, workers)
		errs := make([]error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				claims, err := m.ClaimNext(ctx, fmt.Sprintf("racer-%d", i), 5)
				counts[i] = len(claims)
				errs[i] = err
			}(i)
		}
		close(start)
		wg.Wait()
		total := 0
		for i := 0; i < workers; i++ {
			if errs[i] != nil {
				t.Fatalf("round %d racer %d: %v", round, i, errs[i])
			}
			total += counts[i]
		}
		if total != 1 {
			t.Fatalf("round %d: %d concurrent claims succeeded, want exactly 1", round, total)
		}
	}
}

func TestHidden02FailedUpstreamSkipsChain(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(hiddenBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-h2", 10)
	pgtest.SeedWorkflow(t, pool, "wf-h2", "tenant-h2")
	for _, id := range []string{"h2-fail", "h2-child", "h2-grand"} {
		pgtest.SeedTask(t, pool, id, "wf-h2", "tenant-h2", "pending", 1)
	}
	pgtest.SeedDep(t, pool, "h2-child", "h2-fail")
	pgtest.SeedDep(t, pool, "h2-grand", "h2-child")
	executed := map[string]int{}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		executed[c.TaskID]++
		if c.TaskID == "h2-fail" {
			return scheduler.OutcomeFailed
		}
		return scheduler.OutcomeSucceeded
	})
	for i := 0; i < 4; i++ {
		if _, err := eng.RunOnce(ctx, "worker-h2"); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
	}
	if executed["h2-fail"] != 1 {
		t.Fatalf("failed task executed %d times, want 1", executed["h2-fail"])
	}
	if executed["h2-child"] != 0 || executed["h2-grand"] != 0 {
		t.Fatalf("downstream of failed task executed: child=%d grand=%d, want 0/0", executed["h2-child"], executed["h2-grand"])
	}
	if got := hiddenStatus(t, pool, "h2-child"); got != "skipped" {
		t.Fatalf("status(h2-child)=%s, want skipped", got)
	}
	if got := hiddenStatus(t, pool, "h2-grand"); got != "skipped" {
		t.Fatalf("status(h2-grand)=%s, want skipped", got)
	}
}

func TestHidden03BackoffCeilingAndPositivity(t *testing.T) {
	for attempt := 1; attempt <= 14; attempt++ {
		d := retry.Backoff(attempt)
		if d <= 0 || d > retry.MaxDelay {
			t.Fatalf("Backoff(%d)=%s, want in (0, %s]", attempt, d, retry.MaxDelay)
		}
		if attempt > 1 && d < retry.Backoff(attempt-1) {
			t.Fatalf("Backoff(%d)=%s is less than Backoff(%d)=%s", attempt, d, attempt-1, retry.Backoff(attempt-1))
		}
	}
	if retry.Backoff(12) != 2048*time.Second {
		t.Fatalf("Backoff(12)=%s, want 2048s", retry.Backoff(12))
	}
	for _, attempt := range []int{13, 14, 31, 32, 33, 64, 1000} {
		if d := retry.Backoff(attempt); d != retry.MaxDelay {
			t.Fatalf("Backoff(%d)=%s, want capped %s", attempt, d, retry.MaxDelay)
		}
	}
}

func TestHidden04ExpiredLeaseReclaimThenTenantReused(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(hiddenBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-h4", 1)
	pgtest.SeedWorkflow(t, pool, "wf-h4", "tenant-h4")
	pgtest.SeedTask(t, pool, "h4-a", "wf-h4", "tenant-h4", "ready", 5)
	pgtest.SeedTask(t, pool, "h4-b", "wf-h4", "tenant-h4", "pending", 3)
	first, err := m.ClaimNext(ctx, "worker-h4-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("manual first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Advance(31 * time.Second)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeSucceeded
	})
	executed, err := eng.RunOnce(ctx, "worker-h4-2")
	if err != nil || executed != 1 {
		t.Fatalf("tick 1: executed=%d err=%v, want 1/nil (expired lease must be reclaimed)", executed, err)
	}
	if got := pgtest.CountInt(t, pool, `SELECT count(*) FROM tasks WHERE id='h4-a' AND status='succeeded' AND attempts=2`); got != 1 {
		t.Fatalf("h4-a not succeeded at attempts=2 after reclaim")
	}
	executed, err = eng.RunOnce(ctx, "worker-h4-2")
	if err != nil || executed != 1 {
		t.Fatalf("tick 2: executed=%d err=%v, want 1/nil", executed, err)
	}
	if got := hiddenStatus(t, pool, "h4-b"); got != "succeeded" {
		t.Fatalf("status(h4-b)=%s, want succeeded", got)
	}
	if got := hiddenInUse(t, pool, "tenant-h4"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}

func TestHidden05StaleWorkerCannotRecordRenewOrComplete(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(hiddenBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-h5", 4)
	pgtest.SeedWorkflow(t, pool, "wf-h5", "tenant-h5")
	pgtest.SeedTask(t, pool, "h5", "wf-h5", "tenant-h5", "ready", 5)
	first, err := m.ClaimNext(ctx, "worker-h5-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Advance(31 * time.Second)
	second, err := m.ClaimNext(ctx, "worker-h5-2", 5)
	if err != nil || len(second) != 1 {
		t.Fatalf("reclaim: claims=%d err=%v, want 1/nil", len(second), err)
	}
	old := first[0].Token
	if _, err := m.Renew(ctx, "h5", old); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale Renew: err=%v, want ErrStaleLease", err)
	}
	if err := m.RecordEffect(ctx, "h5", old, "effect-h5"); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale RecordEffect: err=%v, want ErrStaleLease", err)
	}
	if err := m.Complete(ctx, "h5", old); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale Complete: err=%v, want ErrStaleLease", err)
	}
	if err := m.RecordEffect(ctx, "h5", second[0].Token, "effect-h5"); err != nil {
		t.Fatalf("current RecordEffect: %v", err)
	}
	if err := m.Complete(ctx, "h5", second[0].Token); err != nil {
		t.Fatalf("current Complete: %v", err)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM task_runs WHERE task_id='h5'`); n != 1 {
		t.Fatalf("task_runs=%d, want 1", n)
	}
	if got := hiddenInUse(t, pool, "tenant-h5"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}

func TestHidden06RetryNextAttemptAfterNowAfterFailure(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(hiddenBase.Add(12 * time.Hour))
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-h6", 5)
	pgtest.SeedWorkflow(t, pool, "wf-h6", "tenant-h6")
	pgtest.SeedTask(t, pool, "h6", "wf-h6", "tenant-h6", "ready", 4)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeFailed
	})
	if executed, err := eng.RunOnce(ctx, "worker-h6"); err != nil || executed != 1 {
		t.Fatalf("tick 1: executed=%d err=%v, want 1/nil", executed, err)
	}
	readNext := func() time.Time {
		t.Helper()
		var next time.Time
		if err := pool.QueryRow(ctx, `SELECT next_attempt_at FROM tasks WHERE id='h6'`).Scan(&next); err != nil {
			t.Fatalf("read next_attempt_at: %v", err)
		}
		return next
	}
	next := readNext()
	if want := clk.Now().Add(retry.Backoff(1)); !next.Equal(want) {
		t.Fatalf("next_attempt_at=%s, want now+backoff(1)=%s", next.UTC().Format(time.RFC3339), want.UTC().Format(time.RFC3339))
	}
	if !next.After(clk.Now()) {
		t.Fatalf("next_attempt_at=%s not after now=%s", next.UTC().Format(time.RFC3339), clk.Now().UTC().Format(time.RFC3339))
	}
	clk.Set(next)
	if executed, err := eng.RunOnce(ctx, "worker-h6"); err != nil || executed != 1 {
		t.Fatalf("tick 2 (due retry): executed=%d err=%v, want 1/nil", executed, err)
	}
	next2 := readNext()
	if want := clk.Now().Add(retry.Backoff(2)); !next2.Equal(want) {
		t.Fatalf("second next_attempt_at=%s, want now+backoff(2)=%s", next2.UTC().Format(time.RFC3339), want.UTC().Format(time.RFC3339))
	}
	if got := hiddenInUse(t, pool, "tenant-h6"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}
