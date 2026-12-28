// Package lease manages task leases, lease tokens, side-effect records and
// terminal task transitions in PostgreSQL.
package lease

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"schedd"
	"schedd/dag"
	"schedd/quota"
	"schedd/retry"
)

// ErrStaleLease is returned when a caller no longer holds the task lease.
var ErrStaleLease = errors.New("lease: stale or expired lease token")

// Claim describes one successful task claim.
type Claim struct {
	TaskID    string
	TenantID  string
	Worker    string
	Token     int64
	Attempts  int
	ExpiresAt time.Time
}

// Manager owns lease operations for one pool, clock and lease TTL.
type Manager struct {
	pool  *pgxpool.Pool
	clock schedd.Clock
	ttl   time.Duration
}

// NewManager builds a Manager. A nil clock defaults to RealClock; a
// non-positive ttl defaults to 30 seconds.
func NewManager(pool *pgxpool.Pool, clock schedd.Clock, ttl time.Duration) *Manager {
	if clock == nil {
		clock = schedd.RealClock{}
	}
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &Manager{pool: pool, clock: clock, ttl: ttl}
}

// TTL returns the configured lease duration.
func (m *Manager) TTL() time.Duration { return m.ttl }

// Clock returns the manager's clock.
func (m *Manager) Clock() schedd.Clock { return m.clock }

// ClaimNext claims up to limit due tasks for worker. Candidate rows are locked
// with FOR UPDATE SKIP LOCKED so concurrent claimers never pick the same row.
// A running task whose lease is at or past its expiry is reclaimed: the
// expired attempt's concurrency slot is released and the next attempt
// re-acquires a slot in the same transaction, bumping attempts and the lease
// token (the fencing token).
func (m *Manager) ClaimNext(ctx context.Context, worker string, limit int) ([]Claim, error) {
	if limit <= 0 {
		return nil, nil
	}
	now := m.clock.Now()
	rel := now.Add(m.ttl)
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT id, tenant_id, workflow_id, status, attempts, max_attempts
		FROM tasks
		WHERE (status IN ('ready', 'retrying') AND (next_attempt_at IS NULL OR next_attempt_at <= $1))
		   OR (status = 'running' AND lease_expires_at <= $1)
		ORDER BY id
		LIMIT $2
		FOR UPDATE SKIP LOCKED`, now, limit)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		id          string
		tenant      string
		workflow    string
		status      string
		attempts    int
		maxAttempts int
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.tenant, &c.workflow, &c.status, &c.attempts, &c.maxAttempts); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var claims []Claim
	for _, c := range candidates {
		reclaim := c.status == "running"
		if reclaim {
			// The expired attempt is over: hand its concurrency slot back inside
			// this transaction, then continue through the normal acquire path.
			if err := quota.ReleaseTx(ctx, tx, c.tenant); err != nil {
				return nil, err
			}
			if c.attempts >= c.maxAttempts {
				tag, err := tx.Exec(ctx, `
					UPDATE tasks
					SET status = 'failed', lease_owner = NULL, lease_expires_at = NULL,
					    next_attempt_at = NULL, finished_at = $1,
					    last_error = COALESCE(last_error, 'lease expired')
					WHERE id = $2 AND status = 'running'`, now, c.id)
				if err != nil {
					return nil, err
				}
				if tag.RowsAffected() != 1 {
					return nil, fmt.Errorf("expire task %s: lease changed", c.id)
				}
				if err := quota.CheckInvariantTx(ctx, tx, c.tenant); err != nil {
					return nil, err
				}
				if _, err := dag.PropagateTx(ctx, tx, c.workflow); err != nil {
					return nil, err
				}
				continue
			}
		}
		ok, err := quota.AcquireTx(ctx, tx, c.tenant)
		if err != nil {
			return nil, err
		}
		if !ok {
			if reclaim {
				if _, err := tx.Exec(ctx, `
					UPDATE tasks SET status = 'retrying', next_attempt_at = $1,
					    lease_owner = NULL, lease_expires_at = NULL
					WHERE id = $2`, now, c.id); err != nil {
					return nil, err
				}
			}
			continue
		}
		var token int64
		var attempts int
		err = tx.QueryRow(ctx, `
			UPDATE tasks
			SET status = 'running', lease_owner = $1, lease_token = lease_token + 1,
			    lease_expires_at = $2, attempts = attempts + 1, next_attempt_at = NULL,
			    finished_at = NULL
			WHERE id = $3
			RETURNING lease_token, attempts`, worker, rel, c.id).Scan(&token, &attempts)
		if err != nil {
			return nil, fmt.Errorf("claim task %s: %w", c.id, err)
		}
		if err := quota.CheckInvariantTx(ctx, tx, c.tenant); err != nil {
			return nil, err
		}
		claims = append(claims, Claim{TaskID: c.id, TenantID: c.tenant, Worker: worker, Token: token, Attempts: attempts, ExpiresAt: rel})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return claims, nil
}

// Renew extends the lease for taskID by the configured TTL. Only the current
// lease token of a running, unexpired lease may renew; stale callers receive
// ErrStaleLease.
func (m *Manager) Renew(ctx context.Context, taskID string, token int64) (time.Time, error) {
	now := m.clock.Now()
	expires := now.Add(m.ttl)
	var stored time.Time
	err := m.pool.QueryRow(ctx, `
		UPDATE tasks SET lease_expires_at = $1
		WHERE id = $2 AND status = 'running' AND lease_token = $3 AND lease_expires_at > $4
		RETURNING lease_expires_at`, expires, taskID, token, now).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrStaleLease
	}
	if err != nil {
		return time.Time{}, err
	}
	return stored, nil
}

// RecordEffect records one observable side effect for the task attempt
// identified by (taskID, token). The insert is fenced: it succeeds only while
// taskID is running under exactly this token with an unexpired lease, so a
// stale worker cannot duplicate an effect after another worker took over.
func (m *Manager) RecordEffect(ctx context.Context, taskID string, token int64, effectKey string) error {
	now := m.clock.Now()
	tag, err := m.pool.Exec(ctx, `
		INSERT INTO task_runs (task_id, attempt, lease_token, effect_key)
		SELECT t.id, t.attempts, t.lease_token, $4
		FROM tasks t
		WHERE t.id = $1 AND t.status = 'running' AND t.lease_token = $2 AND t.lease_expires_at > $3`,
		taskID, token, now, effectKey)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStaleLease
	}
	return nil
}

// Complete marks taskID succeeded, returns its concurrency slot, checks the
// quota invariant and propagates readiness to dependent tasks in one
// transaction. A stale token is rejected.
func (m *Manager) Complete(ctx context.Context, taskID string, token int64) error {
	now := m.clock.Now()
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var tenant, workflow string
	err = tx.QueryRow(ctx, `
		UPDATE tasks
		SET status = 'succeeded', lease_owner = NULL, lease_expires_at = NULL,
		    next_attempt_at = NULL, finished_at = $1
		WHERE id = $2 AND status = 'running' AND lease_token = $3
		RETURNING tenant_id, workflow_id`, now, taskID, token).Scan(&tenant, &workflow)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStaleLease
	}
	if err != nil {
		return err
	}
	if err := quota.ReleaseTx(ctx, tx, tenant); err != nil {
		return err
	}
	if err := quota.CheckInvariantTx(ctx, tx, tenant); err != nil {
		return err
	}
	if _, err := dag.PropagateTx(ctx, tx, workflow); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Skip marks taskID skipped, returns its concurrency slot, checks the quota
// invariant and propagates terminal dependency state to dependent tasks in one
// transaction. A stale token is rejected.
func (m *Manager) Skip(ctx context.Context, taskID string, token int64) error {
	now := m.clock.Now()
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var tenant, workflow string
	err = tx.QueryRow(ctx, `
		UPDATE tasks
		SET status = 'skipped', lease_owner = NULL, lease_expires_at = NULL,
		    next_attempt_at = NULL, finished_at = $1
		WHERE id = $2 AND status = 'running' AND lease_token = $3
		RETURNING tenant_id, workflow_id`, now, taskID, token).Scan(&tenant, &workflow)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStaleLease
	}
	if err != nil {
		return err
	}
	if err := quota.ReleaseTx(ctx, tx, tenant); err != nil {
		return err
	}
	if err := quota.CheckInvariantTx(ctx, tx, tenant); err != nil {
		return err
	}
	if _, err := dag.PropagateTx(ctx, tx, workflow); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Fail records a failed attempt for taskID: it either schedules a retry using
// the retry policy relative to the injected scheduler clock, or marks the task
// terminally failed once max_attempts is reached. In both cases the concurrency
// slot is returned, the quota invariant is checked and dependency state is
// propagated inside the same transaction. A stale token is rejected.
func (m *Manager) Fail(ctx context.Context, taskID string, token int64, cause string) error {
	now := m.clock.Now()
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var tenant, workflow string
	var attempts, maxAttempts int
	err = tx.QueryRow(ctx, `
		SELECT tenant_id, workflow_id, attempts, max_attempts
		FROM tasks
		WHERE id = $1 AND status = 'running' AND lease_token = $2
		FOR UPDATE`, taskID, token).Scan(&tenant, &workflow, &attempts, &maxAttempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStaleLease
	}
	if err != nil {
		return err
	}

	status := "retrying"
	var nextAttempt *time.Time
	var finished *time.Time
	if attempts >= maxAttempts {
		status = "failed"
		finished = &now
	} else {
		n := now.Add(retry.Backoff(attempts))
		nextAttempt = &n
	}
	_, err = tx.Exec(ctx, `
		UPDATE tasks
		SET status = $1, next_attempt_at = $2, lease_owner = NULL, lease_expires_at = NULL,
		    last_error = $3, finished_at = $4
		WHERE id = $5 AND lease_token = $6`, status, nextAttempt, cause, finished, taskID, token)
	if err != nil {
		return err
	}
	if err := quota.ReleaseTx(ctx, tx, tenant); err != nil {
		return err
	}
	if err := quota.CheckInvariantTx(ctx, tx, tenant); err != nil {
		return err
	}
	if _, err := dag.PropagateTx(ctx, tx, workflow); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
