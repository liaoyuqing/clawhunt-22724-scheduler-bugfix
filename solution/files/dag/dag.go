// Package dag holds the task dependency state machine for workflow DAGs.
package dag

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Status is a task lifecycle state stored in tasks.status.
type Status string

const (
	StatusPending   Status = "pending"
	StatusReady     Status = "ready"
	StatusRunning   Status = "running"
	StatusRetrying  Status = "retrying"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusSkipped   Status = "skipped"
)

// Ready reports whether a pending task whose dependencies have the given
// statuses can be promoted to ready. A task without dependencies is ready.
// Only succeeded dependencies satisfy readiness; skipped and failed ones do
// not let downstream work run.
func Ready(depStatuses []Status) bool {
	for _, s := range depStatuses {
		if s != StatusSucceeded {
			return false
		}
	}
	return true
}

// ShouldSkip reports whether a pending task must be skipped because an
// upstream dependency can never succeed (it is skipped or failed).
func ShouldSkip(depStatuses []Status) bool {
	for _, s := range depStatuses {
		if s == StatusSkipped || s == StatusFailed {
			return true
		}
	}
	return false
}

// PropagateTx promotes pending tasks and skips blocked tasks for one
// workflow inside tx. It repeats until no task changes state and returns the
// number of state transitions.
func PropagateTx(ctx context.Context, tx pgx.Tx, workflowID string) (int, error) {
	changedTotal := 0
	for {
		rows, err := tx.Query(ctx, `
			SELECT t.id,
			       COALESCE(array_agg(d.status ORDER BY d.id)
			                FILTER (WHERE d.status IS NOT NULL), ARRAY[]::text[])
			FROM tasks t
			LEFT JOIN task_deps td ON td.task_id = t.id
			LEFT JOIN tasks d ON d.id = td.depends_on
			WHERE t.workflow_id = $1 AND t.status = 'pending'
			GROUP BY t.id
			ORDER BY t.id`, workflowID)
		if err != nil {
			return changedTotal, err
		}
		type pendingTask struct {
			id   string
			deps []Status
		}
		var pending []pendingTask
		for rows.Next() {
			var id string
			var raw []string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return changedTotal, err
			}
			deps := make([]Status, len(raw))
			for i, s := range raw {
				deps[i] = Status(s)
			}
			pending = append(pending, pendingTask{id: id, deps: deps})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return changedTotal, err
		}
		changed := 0
		for _, p := range pending {
			next := ""
			switch {
			case ShouldSkip(p.deps):
				next = string(StatusSkipped)
			case Ready(p.deps):
				next = string(StatusReady)
			}
			if next == "" {
				continue
			}
			tag, err := tx.Exec(ctx, `UPDATE tasks SET status = $1 WHERE id = $2 AND status = 'pending'`, next, p.id)
			if err != nil {
				return changedTotal, err
			}
			changed += int(tag.RowsAffected())
		}
		changedTotal += changed
		if changed == 0 {
			return changedTotal, nil
		}
	}
}
