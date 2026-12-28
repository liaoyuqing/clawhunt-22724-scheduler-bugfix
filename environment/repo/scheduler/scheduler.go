// Package scheduler runs one scheduling tick of the schedd workflow engine.
package scheduler

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
	"schedd/dag"
	"schedd/lease"
)

// Outcome is the handler's verdict for one claimed task attempt.
type Outcome int

const (
	// OutcomeSucceeded marks the attempt successful.
	OutcomeSucceeded Outcome = iota
	// OutcomeSkipped marks the task skipped by its own business condition.
	OutcomeSkipped
	// OutcomeFailed records a failed attempt (retry policy decides what is next).
	OutcomeFailed
)

// Handler executes one claimed attempt and returns its outcome.
type Handler func(ctx context.Context, c lease.Claim) Outcome

// Engine composes DAG propagation, lease claims and outcome finalization.
type Engine struct {
	pool      *pgxpool.Pool
	leases    *lease.Manager
	clock     schedd.Clock
	handler   Handler
	batchSize int
}

// NewEngine builds an Engine. A nil clock defaults to RealClock; a nil
// handler treats every claimed task as succeeded.
func NewEngine(pool *pgxpool.Pool, leases *lease.Manager, clock schedd.Clock, handler Handler) *Engine {
	if clock == nil {
		clock = schedd.RealClock{}
	}
	return &Engine{pool: pool, leases: leases, clock: clock, handler: handler, batchSize: 64}
}

// SetBatchSize changes the maximum number of tasks claimed per tick.
func (e *Engine) SetBatchSize(n int) {
	if n > 0 {
		e.batchSize = n
	}
}

// RunOnce executes one tick: propagate DAG readiness, claim due tasks, run the
// handler for each claim, finalize the outcome and propagate again. It returns
// the number of attempts whose outcome was recorded.
func (e *Engine) RunOnce(ctx context.Context, worker string) (int, error) {
	if err := e.propagateAll(ctx); err != nil {
		return 0, err
	}
	claims, err := e.leases.ClaimNext(ctx, worker, e.batchSize)
	if err != nil {
		return 0, err
	}
	executed := 0
	for _, c := range claims {
		outcome := OutcomeSucceeded
		if e.handler != nil {
			outcome = e.handler(ctx, c)
		}
		var ferr error
		switch outcome {
		case OutcomeSucceeded:
			ferr = e.leases.Complete(ctx, c.TaskID, c.Token)
		case OutcomeSkipped:
			ferr = e.leases.Skip(ctx, c.TaskID, c.Token)
		case OutcomeFailed:
			ferr = e.leases.Fail(ctx, c.TaskID, c.Token, "handler reported failure")
		}
		if ferr != nil {
			if errors.Is(ferr, lease.ErrStaleLease) {
				continue
			}
			return executed, ferr
		}
		executed++
	}
	if err := e.propagateAll(ctx); err != nil {
		return executed, err
	}
	return executed, nil
}

func (e *Engine) propagateAll(ctx context.Context) error {
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT DISTINCT workflow_id FROM tasks WHERE status = 'pending' ORDER BY workflow_id`)
	if err != nil {
		return err
	}
	var workflows []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		workflows = append(workflows, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range workflows {
		if _, err := dag.PropagateTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
