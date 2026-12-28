// Command repro repeats the four production incidents from instruction.md
// against a live PostgreSQL 16 and prints one machine-readable line per
// observation. It exits non-zero when observations do not match -expect.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
	"schedd/lease"
	"schedd/pgtest"
	"schedd/quota"
	"schedd/retry"
	"schedd/scheduler"
)

var base = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

type fixture struct {
	Seed     int64    `json:"seed"`
	Tenant   string   `json:"tenant"`
	Workflow string   `json:"workflow"`
	Tasks    []string `json:"tasks"`
}

type observation struct {
	name  string
	val   int64
	fixed int64
	buggy string // expression description, evaluated by buggyOK
}

func buggyOK(name string, v int64) bool {
	switch name {
	case "duplicate_effects":
		return v >= 2
	case "skipped_downstream_executed":
		return v >= 1
	case "backoff_attempt32_seconds":
		return v < 0
	case "backoff_attempt64_seconds":
		return v == 0
	case "retry_next_after_now_seconds":
		return v < 0
	case "quota_in_use_after_20_failures":
		return v >= 1
	case "new_task_after_failures_scheduled":
		return v == 0
	case "expiry_boundary_reclaim_success":
		return v == 0
	}
	return false
}

func buggyExpr(name string) string {
	switch name {
	case "duplicate_effects":
		return ">=2"
	case "skipped_downstream_executed":
		return ">=1"
	case "backoff_attempt32_seconds":
		return "<0"
	case "backoff_attempt64_seconds":
		return "==0"
	case "retry_next_after_now_seconds":
		return "<0"
	case "quota_in_use_after_20_failures":
		return ">=1"
	case "new_task_after_failures_scheduled":
		return "==0"
	case "expiry_boundary_reclaim_success":
		return "==0"
	}
	return "?"
}

func setup(ctx context.Context) (*pgxpool.Pool, func(), error) {
	return pgtest.Setup(ctx, pgtest.DSN())
}

func exec(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) error {
	_, err := pool.Exec(ctx, sql, args...)
	return err
}

func seedTenantWorkflow(ctx context.Context, pool *pgxpool.Pool, tenant, workflow string, maxConcurrency int) error {
	if err := exec(ctx, pool, `INSERT INTO tenants (id, max_concurrency) VALUES ($1, $2)`, tenant, maxConcurrency); err != nil {
		return err
	}
	return exec(ctx, pool, `INSERT INTO workflows (id, tenant_id) VALUES ($1, $2)`, workflow, tenant)
}

func seedTask(ctx context.Context, pool *pgxpool.Pool, id, workflow, tenant, status string, maxAttempts int) error {
	return exec(ctx, pool, `INSERT INTO tasks (id, workflow_id, tenant_id, status, max_attempts) VALUES ($1,$2,$3,$4,$5)`, id, workflow, tenant, status, maxAttempts)
}

func scenarioDuplicate(ctx context.Context, fx fixture) (int64, error) {
	pool, cleanup, err := setup(ctx)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	clk := schedd.NewManualClock(base)
	m := lease.NewManager(pool, clk, 30*time.Second)
	tenant, wf, task := fx.Tenant+"-dup", fx.Workflow+"-dup", fx.Tasks[0]+"-dup"
	if err := seedTenantWorkflow(ctx, pool, tenant, wf, 5); err != nil {
		return 0, err
	}
	if err := seedTask(ctx, pool, task, wf, tenant, "ready", 3); err != nil {
		return 0, err
	}
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		return 0, fmt.Errorf("first claim: claims=%d err=%v", len(first), err)
	}
	clk.Advance(31 * time.Second)
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil || len(second) != 1 {
		return 0, fmt.Errorf("reclaim: claims=%d err=%v", len(second), err)
	}
	if err := m.RecordEffect(ctx, task, second[0].Token, "effect-dup"); err != nil {
		return 0, err
	}
	_ = m.RecordEffect(ctx, task, first[0].Token, "effect-dup")
	var n int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM task_runs WHERE task_id = $1`, task).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

func scenarioSkippedChain(ctx context.Context, fx fixture) (int64, error) {
	pool, cleanup, err := setup(ctx)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	clk := schedd.NewManualClock(base)
	m := lease.NewManager(pool, clk, 30*time.Second)
	tenant, wf := fx.Tenant+"-dag", fx.Workflow+"-dag"
	skip, mid, tail := fx.Tasks[0]+"-skip", fx.Tasks[0]+"-mid", fx.Tasks[0]+"-tail"
	if err := seedTenantWorkflow(ctx, pool, tenant, wf, 10); err != nil {
		return 0, err
	}
	for _, id := range []string{skip, mid, tail} {
		if err := seedTask(ctx, pool, id, wf, tenant, "pending", 1); err != nil {
			return 0, err
		}
	}
	if err := exec(ctx, pool, `INSERT INTO task_deps (task_id, depends_on) VALUES ($1,$2),($3,$4)`, mid, skip, tail, mid); err != nil {
		return 0, err
	}
	executed := map[string]int64{}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		executed[c.TaskID]++
		if c.TaskID == skip {
			return scheduler.OutcomeSkipped
		}
		return scheduler.OutcomeSucceeded
	})
	for i := 0; i < 5; i++ {
		if _, err := eng.RunOnce(ctx, "worker-1"); err != nil {
			return 0, err
		}
	}
	return executed[mid] + executed[tail], nil
}

func scenarioRetryClock(ctx context.Context, fx fixture) (int64, error) {
	pool, cleanup, err := setup(ctx)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	clk := schedd.NewManualClock(base)
	m := lease.NewManager(pool, clk, 30*time.Second)
	tenant, wf, task := fx.Tenant+"-clk", fx.Workflow+"-clk", fx.Tasks[1]+"-clk"
	if err := seedTenantWorkflow(ctx, pool, tenant, wf, 5); err != nil {
		return 0, err
	}
	if err := seedTask(ctx, pool, task, wf, tenant, "ready", 5); err != nil {
		return 0, err
	}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		return scheduler.OutcomeFailed
	})
	executed, err := eng.RunOnce(ctx, "worker-1")
	if err != nil || executed != 1 {
		return 0, fmt.Errorf("RunOnce: executed=%d err=%v", executed, err)
	}
	var next time.Time
	if err := pool.QueryRow(ctx, `SELECT next_attempt_at FROM tasks WHERE id = $1`, task).Scan(&next); err != nil {
		return 0, err
	}
	return int64(next.Sub(clk.Now()) / time.Second), nil
}

func scenarioQuota(ctx context.Context, fx fixture) (map[string]int64, error) {
	out := map[string]int64{}
	pool, cleanup, err := setup(ctx)
	if err != nil {
		return out, err
	}
	defer cleanup()
	clk := schedd.NewManualClock(base)
	m := lease.NewManager(pool, clk, 30*time.Second)
	tenant, wf := fx.Tenant+"-quota", fx.Workflow+"-quota"
	failTask, nextTask := fx.Tasks[0]+"-fail", fx.Tasks[1]+"-next"
	if err := seedTenantWorkflow(ctx, pool, tenant, wf, 1); err != nil {
		return out, err
	}
	if err := seedTask(ctx, pool, failTask, wf, tenant, "ready", 25); err != nil {
		return out, err
	}
	if err := seedTask(ctx, pool, nextTask, wf, tenant, "pending", 3); err != nil {
		return out, err
	}
	eng := scheduler.NewEngine(pool, m, clk, func(ctx context.Context, c lease.Claim) scheduler.Outcome {
		if c.TaskID == nextTask {
			return scheduler.OutcomeSucceeded
		}
		return scheduler.OutcomeFailed
	})
	for i := 0; i < 20; i++ {
		executed, err := eng.RunOnce(ctx, "worker-1")
		if err != nil {
			return out, err
		}
		if executed == 1 && i < 19 {
			var next time.Time
			if err := pool.QueryRow(ctx, `SELECT next_attempt_at FROM tasks WHERE id = $1`, failTask).Scan(&next); err != nil {
				return out, err
			}
			clk.Set(next.Add(time.Second))
		}
	}
	inUse, err := quota.InUse(ctx, pool, tenant)
	if err != nil {
		return out, err
	}
	out["quota_in_use_after_20_failures"] = int64(inUse)
	executed, err := eng.RunOnce(ctx, "worker-1")
	if err != nil {
		return out, err
	}
	if executed == 1 {
		out["new_task_after_failures_scheduled"] = 1
	} else {
		out["new_task_after_failures_scheduled"] = 0
	}
	return out, nil
}

func scenarioExpiryBoundary(ctx context.Context, fx fixture) (int64, error) {
	pool, cleanup, err := setup(ctx)
	if err != nil {
		return 0, err
	}
	defer cleanup()
	clk := schedd.NewManualClock(base)
	m := lease.NewManager(pool, clk, 30*time.Second)
	tenant, wf, task := fx.Tenant+"-bnd", fx.Workflow+"-bnd", fx.Tasks[2]+"-bnd"
	if err := seedTenantWorkflow(ctx, pool, tenant, wf, 1); err != nil {
		return 0, err
	}
	if err := seedTask(ctx, pool, task, wf, tenant, "ready", 3); err != nil {
		return 0, err
	}
	first, err := m.ClaimNext(ctx, "worker-1", 5)
	if err != nil || len(first) != 1 {
		return 0, fmt.Errorf("first claim: claims=%d err=%v", len(first), err)
	}
	clk.Set(base.Add(30 * time.Second))
	second, err := m.ClaimNext(ctx, "worker-2", 5)
	if err != nil {
		return 0, err
	}
	return int64(len(second)), nil
}

func main() {
	expect := flag.String("expect", "fixed", "fixed or buggy")
	fixtures := flag.String("fixtures", "testdata/seed_workflows.json", "fixture json path")
	flag.Parse()
	raw, err := os.ReadFile(*fixtures)
	if err != nil {
		fmt.Fprintf(os.Stderr, "repro: read fixtures: %v\n", err)
		os.Exit(2)
	}
	var fx fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		fmt.Fprintf(os.Stderr, "repro: parse fixtures: %v\n", err)
		os.Exit(2)
	}
	if len(fx.Tasks) < 3 || fx.Tenant == "" || fx.Workflow == "" {
		fmt.Fprintln(os.Stderr, "repro: fixture needs tenant, workflow and three tasks")
		os.Exit(2)
	}
	ctx := context.Background()
	var obs []observation
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "repro: %v\n", err)
		os.Exit(2)
	}

	dups, err := scenarioDuplicate(ctx, fx)
	if err != nil {
		fail(err)
	}
	obs = append(obs, observation{name: "duplicate_effects", val: dups, fixed: 1})
	skipExec, err := scenarioSkippedChain(ctx, fx)
	if err != nil {
		fail(err)
	}
	obs = append(obs, observation{name: "skipped_downstream_executed", val: skipExec, fixed: 0})
	obs = append(obs, observation{name: "backoff_attempt32_seconds", val: int64(retry.Backoff(32) / time.Second), fixed: 3600})
	obs = append(obs, observation{name: "backoff_attempt64_seconds", val: int64(retry.Backoff(64) / time.Second), fixed: 3600})
	retryDelta, err := scenarioRetryClock(ctx, fx)
	if err != nil {
		fail(err)
	}
	obs = append(obs, observation{name: "retry_next_after_now_seconds", val: retryDelta, fixed: 1})
	q, err := scenarioQuota(ctx, fx)
	if err != nil {
		fail(err)
	}
	obs = append(obs, observation{name: "quota_in_use_after_20_failures", val: q["quota_in_use_after_20_failures"], fixed: 0})
	obs = append(obs, observation{name: "new_task_after_failures_scheduled", val: q["new_task_after_failures_scheduled"], fixed: 1})
	boundary, err := scenarioExpiryBoundary(ctx, fx)
	if err != nil {
		fail(err)
	}
	obs = append(obs, observation{name: "expiry_boundary_reclaim_success", val: boundary, fixed: 1})

	if *expect != "fixed" && *expect != "buggy" {
		fmt.Fprintln(os.Stderr, "repro: -expect must be fixed or buggy")
		os.Exit(2)
	}
	allOK := true
	for _, o := range obs {
		ok := false
		if *expect == "fixed" {
			ok = o.val == o.fixed
		} else {
			ok = buggyOK(o.name, o.val)
		}
		if !ok {
			allOK = false
		}
		fmt.Printf("scenario=%s value=%d expect_%s=%d expect_buggy:%s status=%s\n", o.name, o.val, *expect, o.fixed, buggyExpr(o.name), map[bool]string{true: "OK", false: "MISMATCH"}[ok])
	}
	if !allOK {
		fmt.Printf("REPRO_FAILED mode=%s\n", *expect)
		os.Exit(1)
	}
	fmt.Printf("REPRO_OK mode=%s checks=%d seed=%d\n", *expect, len(obs), fx.Seed)
}
