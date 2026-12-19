package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// CronJob is a cron job Keel writes to the server. SiteID is nil for a job
// that runs as root.
type CronJob struct {
	ID          int64     `json:"id"`
	ServerID    int64     `json:"server_id"`
	SiteID      *int64    `json:"site_id"`
	Domain      string    `json:"domain"` // the site's domain, "" for root
	Schedule    string    `json:"schedule"`
	Command     string    `json:"command"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
}

const cronCols = `c.id, c.server_id, c.site_id, COALESCE(s.domain, ''), c.schedule, c.command, c.description, c.enabled, c.created_at`
const cronFrom = ` FROM cron_jobs c LEFT JOIN sites s ON s.id = c.site_id`

func scanCronJob(row pgx.Row) (CronJob, error) {
	var j CronJob
	err := row.Scan(&j.ID, &j.ServerID, &j.SiteID, &j.Domain, &j.Schedule, &j.Command, &j.Description, &j.Enabled, &j.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return j, ErrNotFound
	}
	return j, err
}

func queryCronJobs(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, args ...any) ([]CronJob, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CronJob{}
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) ListCronJobs(ctx context.Context, userID, serverID int64) ([]CronJob, error) {
	return queryCronJobs(ctx, s.db, `SELECT `+cronCols+cronFrom+` WHERE c.user_id=$1 AND c.server_id=$2
		ORDER BY s.domain NULLS FIRST, c.id`, userID, serverID)
}

func (s *Store) GetCronJob(ctx context.Context, userID, id int64) (CronJob, error) {
	return scanCronJob(s.db.QueryRow(ctx, `SELECT `+cronCols+cronFrom+` WHERE c.id=$1 AND c.user_id=$2`, id, userID))
}

// CronTx is a transaction that holds a server's cron lock, so changes to its
// cron jobs and root tools happen one at a time and the file written to the
// server always matches the rows committed after it.
type CronTx struct {
	tx       pgx.Tx
	serverID int64
}

// cronLockClass tells Keel's cron locks apart from other advisory locks.
const cronLockClass = 1001

// WithCronLock runs fn in a transaction holding the server's cron lock. The
// transaction commits only if fn returns nil.
func (s *Store) WithCronLock(ctx context.Context, serverID int64, fn func(c CronTx) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, ($2 % 2147483647)::int)`, cronLockClass, serverID); err != nil {
			return err
		}
		return fn(CronTx{tx: tx, serverID: serverID})
	})
}

func (c CronTx) Create(ctx context.Context, userID int64, siteID *int64, schedule, command, description string, enabled bool) (int64, error) {
	var id int64
	err := c.tx.QueryRow(ctx, `INSERT INTO cron_jobs(user_id, server_id, site_id, schedule, command, description, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, userID, c.serverID, siteID, schedule, command, description, enabled).Scan(&id)
	return id, err
}

func (c CronTx) Update(ctx context.Context, id int64, schedule, command, description string, enabled bool) error {
	_, err := c.tx.Exec(ctx, `UPDATE cron_jobs SET schedule=$2, command=$3, description=$4, enabled=$5 WHERE id=$1 AND server_id=$6`,
		id, schedule, command, description, enabled, c.serverID)
	return err
}

func (c CronTx) Delete(ctx context.Context, id int64) error {
	_, err := c.tx.Exec(ctx, `DELETE FROM cron_jobs WHERE id=$1 AND server_id=$2`, id, c.serverID)
	return err
}

// Enabled lists the enabled jobs of one user on the server, as they go into
// its cron file: a site's jobs, or root's when siteID is nil.
func (c CronTx) Enabled(ctx context.Context, siteID *int64) ([]CronJob, error) {
	return queryCronJobs(ctx, c.tx, `SELECT `+cronCols+cronFrom+` WHERE c.server_id=$1 AND c.site_id IS NOT DISTINCT FROM $2 AND c.enabled
		ORDER BY c.id`, c.serverID, siteID)
}

func (c CronTx) SetRootTools(ctx context.Context, on bool) error {
	_, err := c.tx.Exec(ctx, `UPDATE servers SET root_tools=$2 WHERE id=$1`, c.serverID, on)
	return err
}

// RootTools reads the server's root tools switch under the lock, so a root
// job can't be written just after the switch was turned off.
func (c CronTx) RootTools(ctx context.Context) (bool, error) {
	var on bool
	err := c.tx.QueryRow(ctx, `SELECT root_tools FROM servers WHERE id=$1`, c.serverID).Scan(&on)
	return on, err
}
