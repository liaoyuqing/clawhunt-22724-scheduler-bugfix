// Package quota tracks per-tenant concurrency slots in PostgreSQL.
package quota

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrInvariant means a tenant's in_use counter is outside [0, max_concurrency].
var ErrInvariant = errors.New("quota: in_use outside [0, max_concurrency]")

// AcquireTx reserves one concurrency slot for tenantID inside tx. It returns
// false when the tenant has no free slot. A missing tenant also yields false.
func AcquireTx(ctx context.Context, tx pgx.Tx, tenantID string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE tenants SET in_use = in_use + 1 WHERE id = $1 AND in_use < max_concurrency`, tenantID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseTx returns one concurrency slot for tenantID inside tx. Releasing a
// tenant that already holds zero slots is a no-op.
func ReleaseTx(ctx context.Context, tx pgx.Tx, tenantID string) error {
	_, err := tx.Exec(ctx, `UPDATE tenants SET in_use = in_use - 1 WHERE id = $1 AND in_use > 0`, tenantID)
	return err
}

// CheckInvariantTx fails when in_use is outside [0, max_concurrency].
func CheckInvariantTx(ctx context.Context, tx pgx.Tx, tenantID string) error {
	var inUse, max int
	err := tx.QueryRow(ctx, `SELECT in_use, max_concurrency FROM tenants WHERE id = $1`, tenantID).Scan(&inUse, &max)
	if err != nil {
		return err
	}
	if inUse < 0 || inUse > max {
		return fmt.Errorf("%w: tenant=%s in_use=%d max=%d", ErrInvariant, tenantID, inUse, max)
	}
	return nil
}

// InUse reads the tenant's current in_use counter.
func InUse(ctx context.Context, pool *pgxpool.Pool, tenantID string) (int, error) {
	var inUse int
	err := pool.QueryRow(ctx, `SELECT in_use FROM tenants WHERE id = $1`, tenantID).Scan(&inUse)
	return inUse, err
}
