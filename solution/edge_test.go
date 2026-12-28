// Package edge_test holds boundary regression tests added with the reference
// solution. solve.sh copies this file to tests/edge/edge_test.go in the repo.
package edge_test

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

var edgeBase = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func edgeStatus(t *testing.T, pool *pgxpool.Pool, taskID string) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM tasks WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("read status(%s): %v", taskID, err)
	}
	return status
}

func edgeInUse(t *testing.T, pool *pgxpool.Pool, tenantID string) int {
	t.Helper()
	n, err := quota.InUse(context.Background(), pool, tenantID)
	if err != nil {
		t.Fatalf("InUse(%s): %v", tenantID, err)
	}
	return n
}

func TestEdge01ConcurrentClaimSingleWinner(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(edgeBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-race", 12)
	pgtest.SeedWorkflow(t, pool, "wf-race", "tenant-race")
	pgtest.SeedTask(t, pool, "task-race", "wf-race", "tenant-race", "ready", 3)
	for round := 0; round < 3; round++ {
		pgtest.Exec(t, pool, `UPDATE tasks SET status='ready', lease_owner=NULL, lease_expires_at=NULL, lease_token=0, attempts=0, next_attempt_at=NULL WHERE id='task-race'`)
		pgtest.Exec(t, pool, `UPDATE tenants SET in_use=0 WHERE id='tenant-race'`)
		const workers = 12
		start := make(chan struct{})
		var wg sync.WaitGroup
		counts := make([]int, workers)
		errs := make([]error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				claims, err := m.ClaimNext(ctx, fmt.Sprintf("worker-%d", i), 5)
				counts[i] = len(claims)
				errs[i] = err
			}(i)
		}
		close(start)
		wg.Wait()
		total := 0
		for i := 0; i < workers; i++ {
			if errs[i] != nil {
				t.Fatalf("round %d worker %d: %v", round, i, errs[i])
			}
			total += counts[i]
		}
		if total != 1 {
			t.Fatalf("round %d: %d concurrent claims succeeded, want exactly 1", round, total)
		}
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM tasks WHERE id='task-race' AND attempts=1 AND lease_token=1`); n != 1 {
		t.Fatalf("winner state attempts=1 token=1 not found (rows=%d)", n)
	}
}

func TestEdge02SkippedChainSkipsAllDownstream(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(edgeBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-chain", 10)
	pgtest.SeedWorkflow(t, pool, "wf-chain", "tenant-chain")
	for _, id := range []string{"edge-skip-a", "edge-skip-b", "edge-skip-c", "edge-skip-d", "edge-skip-e"} {
		pgtest.SeedTask(t, pool, id, "wf-chain", "tenant-chain", "pending", 1)
	}
	pgtest.SeedDep(t, pool, "edge-skip-b", "edge-skip-a")
	pgtest.SeedDep(t, pool, "edge-skip-c", "edge-skip-b")
	pgtest.SeedDep(t, pool, "edge-skip-d", "edge-skip-c")
	executed := map[string]int{}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		executed[c.TaskID]++
		if c.TaskID == "edge-skip-a" {
			return scheduler.OutcomeSkipped
		}
		return scheduler.OutcomeSucceeded
	})
	for i := 0; i < 5; i++ {
		if _, err := eng.RunOnce(ctx, "worker-1"); err != nil {
			t.Fatalf("tick %d: %v", i, err)
		}
	}
	if executed["edge-skip-a"] != 1 || executed["edge-skip-e"] != 1 {
		t.Fatalf("executed a=%d e=%d, want 1/1", executed["edge-skip-a"], executed["edge-skip-e"])
	}
	for _, id := range []string{"edge-skip-b", "edge-skip-c", "edge-skip-d"} {
		if executed[id] != 0 {
			t.Fatalf("%s executed %d times downstream of a skipped task, want 0", id, executed[id])
		}
		if got := edgeStatus(t, pool, id); got != "skipped" {
			t.Fatalf("status(%s)=%s, want skipped", id, got)
		}
	}
	if got := edgeStatus(t, pool, "edge-skip-e"); got != "succeeded" {
		t.Fatalf("status(edge-skip-e)=%s, want succeeded", got)
	}
}

func TestEdge03BackoffBoundarySaturates(t *testing.T) {
	want := map[int]time.Duration{
		1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second,
		10: 512 * time.Second, 11: 1024 * time.Second, 12: 2048 * time.Second,
		13: retry.MaxDelay, 31: retry.MaxDelay, 32: retry.MaxDelay,
		63: retry.MaxDelay, 64: retry.MaxDelay, 1000: retry.MaxDelay,
	}
	for attempt, expected := range want {
		if got := retry.Backoff(attempt); got != expected {
			t.Fatalf("Backoff(%d)=%s, want %s", attempt, got, expected)
		}
	}
	for attempt := 1; attempt <= 100; attempt++ {
		d := retry.Backoff(attempt)
		if d <= 0 || d > retry.MaxDelay {
			t.Fatalf("Backoff(%d)=%s, want in (0, %s]", attempt, d, retry.MaxDelay)
		}
		if attempt > 1 && d < retry.Backoff(attempt-1) {
			t.Fatalf("Backoff(%d)=%s < Backoff(%d)=%s", attempt, d, attempt-1, retry.Backoff(attempt-1))
		}
	}
}

func TestEdge04FailureReturnsQuotaAcrossManyFailures(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(edgeBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-many", 1)
	pgtest.SeedWorkflow(t, pool, "wf-many", "tenant-many")
	pgtest.SeedTask(t, pool, "task-many-1", "wf-many", "tenant-many", "ready", 25)
	pgtest.SeedTask(t, pool, "task-many-2", "wf-many", "tenant-many", "pending", 3)
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		if c.TaskID == "task-many-2" {
			return scheduler.OutcomeSucceeded
		}
		return scheduler.OutcomeFailed
	})
	for i := 1; i <= 20; i++ {
		executed, err := eng.RunOnce(ctx, "worker-1")
		if err != nil || executed != 1 {
			t.Fatalf("failure tick %d: executed=%d err=%v, want 1/nil", i, executed, err)
		}
		if got := edgeInUse(t, pool, "tenant-many"); got != 0 {
			t.Fatalf("in_use after failure %d=%d, want 0", i, got)
		}
		var next time.Time
		if err := pool.QueryRow(ctx, `SELECT next_attempt_at FROM tasks WHERE id='task-many-1'`).Scan(&next); err != nil {
			t.Fatalf("read next_attempt_at: %v", err)
		}
		if !next.After(clk.Now()) {
			t.Fatalf("failure %d: next_attempt_at=%s not after now=%s", i, next.UTC().Format(time.RFC3339), clk.Now().UTC().Format(time.RFC3339))
		}
		if i < 20 {
			clk.Set(next.Add(time.Second))
		}
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM tasks WHERE id='task-many-1' AND attempts=20 AND status='retrying'`); n != 1 {
		t.Fatalf("task-many-1 not at attempts=20/retrying (rows=%d)", n)
	}
	executed, err := eng.RunOnce(ctx, "worker-1")
	if err != nil || executed != 1 {
		t.Fatalf("tick after 20 failures: executed=%d err=%v, want 1/nil (new task in same tenant)", executed, err)
	}
	if got := edgeStatus(t, pool, "task-many-2"); got != "succeeded" {
		t.Fatalf("status(task-many-2)=%s, want succeeded", got)
	}
	if got := edgeInUse(t, pool, "tenant-many"); got != 0 {
		t.Fatalf("in_use after new task=%d, want 0", got)
	}
}

func TestEdge05StaleEffectAndCompleteFenced(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(edgeBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-fence", 4)
	pgtest.SeedWorkflow(t, pool, "wf-fence", "tenant-fence")
	pgtest.SeedTask(t, pool, "task-fence", "wf-fence", "tenant-fence", "ready", 5)
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Advance(31 * time.Second)
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil || len(second) != 1 {
		t.Fatalf("reclaim: claims=%d err=%v, want 1/nil", len(second), err)
	}
	if err := m.RecordEffect(ctx, "task-fence", second[0].Token, "effect-e5"); err != nil {
		t.Fatalf("current holder RecordEffect: %v", err)
	}
	if err := m.RecordEffect(ctx, "task-fence", first[0].Token, "effect-e5"); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale RecordEffect: err=%v, want ErrStaleLease", err)
	}
	if err := m.Complete(ctx, "task-fence", first[0].Token); !errors.Is(err, lease.ErrStaleLease) {
		t.Fatalf("stale Complete: err=%v, want ErrStaleLease", err)
	}
	if n := pgtest.CountInt(t, pool, `SELECT count(*) FROM task_runs WHERE task_id='task-fence'`); n != 1 {
		t.Fatalf("task_runs=%d, want 1", n)
	}
	if err := m.Complete(ctx, "task-fence", second[0].Token); err != nil {
		t.Fatalf("current holder Complete: %v", err)
	}
	if got := edgeStatus(t, pool, "task-fence"); got != "succeeded" {
		t.Fatalf("status=%s, want succeeded", got)
	}
	if got := edgeInUse(t, pool, "tenant-fence"); got != 0 {
		t.Fatalf("in_use=%d, want 0", got)
	}
}

func TestEdge06ExpiryBoundaryReclaimWithSingleSlot(t *testing.T) {
	ctx := context.Background()
	pool := pgtest.New(t)
	clk := schedd.NewManualClock(edgeBase)
	m := lease.NewManager(pool, clk, 30*time.Second)
	pgtest.SeedTenant(t, pool, "tenant-b1", 1)
	pgtest.SeedWorkflow(t, pool, "wf-b1", "tenant-b1")
	pgtest.SeedTask(t, pool, "task-b1", "wf-b1", "tenant-b1", "ready", 5)
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: claims=%d err=%v, want 1/nil", len(first), err)
	}
	clk.Set(edgeBase.Add(30 * time.Second))
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if len(second) != 1 || second[0].Attempts != 2 || second[0].Token != first[0].Token+1 {
		t.Fatalf("exact-boundary reclaim with a single slot failed: claims=%+v", second)
	}
	if got := edgeInUse(t, pool, "tenant-b1"); got != 1 {
		t.Fatalf("in_use after reclaim=%d, want 1", got)
	}
	if err := m.Complete(ctx, "task-b1", second[0].Token); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if got := edgeInUse(t, pool, "tenant-b1"); got != 0 {
		t.Fatalf("in_use after complete=%d, want 0", got)
	}
}
