package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Worker kinds: an app site's web process, or any other command.
const (
	WorkerPlain = "worker"
	WorkerApp   = "app"
)

var ErrAppExists = errors.New("the site already has an app process")

// Worker is a long-running command of a site, run by Supervisor.
type Worker struct {
	ID        int64     `json:"id"`
	ServerID  int64     `json:"server_id"`
	SiteID    int64     `json:"site_id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Command   string    `json:"command"`
	Directory string    `json:"directory"`
	Processes int       `json:"processes"`
	StopWait  int       `json:"stop_wait"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

const workerCols = `id, server_id, site_id, kind, name, command, directory, processes, stop_wait, enabled, created_at`

func scanWorker(row pgx.Row) (Worker, error) {
	var w Worker
	err := row.Scan(&w.ID, &w.ServerID, &w.SiteID, &w.Kind, &w.Name, &w.Command, &w.Directory, &w.Processes, &w.StopWait, &w.Enabled, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	return w, err
}

func queryWorkers(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, args ...any) ([]Worker, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Worker{}
	for rows.Next() {
		w, err := scanWorker(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) ListWorkers(ctx context.Context, userID, siteID int64) ([]Worker, error) {
	return queryWorkers(ctx, s.db, `SELECT `+workerCols+` FROM workers WHERE user_id=$1 AND site_id=$2 ORDER BY id`, userID, siteID)
}

func (s *Store) GetWorker(ctx context.Context, userID, id int64) (Worker, error) {
	return scanWorker(s.db.QueryRow(ctx, `SELECT `+workerCols+` FROM workers WHERE user_id=$1 AND id=$2`, userID, id))
}

// WorkerTx is a transaction that holds a site's worker lock, so changes to
// its workers happen one at a time and the file written to the server
// always matches the rows committed after it.
type WorkerTx struct {
	tx     pgx.Tx
	siteID int64
}

const workerLockClass = 1002

// WithWorkerLock runs fn in a transaction holding the site's worker lock.
// The transaction commits only if fn returns nil.
func (s *Store) WithWorkerLock(ctx context.Context, siteID int64, fn func(c WorkerTx) error) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, ($2 % 2147483647)::int)`, workerLockClass, siteID); err != nil {
			return err
		}
		return fn(WorkerTx{tx: tx, siteID: siteID})
	})
}

func (c WorkerTx) Count(ctx context.Context) (int, error) {
	var n int
	err := c.tx.QueryRow(ctx, `SELECT count(*) FROM workers WHERE site_id=$1`, c.siteID).Scan(&n)
	return n, err
}

func (c WorkerTx) Create(ctx context.Context, userID, serverID int64, w Worker) (Worker, error) {
	if w.Kind == "" {
		w.Kind = WorkerPlain
	}
	made, err := scanWorker(c.tx.QueryRow(ctx, `INSERT INTO workers(user_id, server_id, site_id, kind, name, command, directory, processes, stop_wait, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+workerCols,
		userID, serverID, c.siteID, w.Kind, w.Name, w.Command, w.Directory, w.Processes, w.StopWait, w.Enabled))
	if uniqueViolation(err) == "workers_site_app_key" {
		return made, ErrAppExists
	}
	return made, err
}

// AppWorker returns the site's app process, or ErrNotFound.
func (s *Store) AppWorker(ctx context.Context, siteID int64) (Worker, error) {
	return scanWorker(s.db.QueryRow(ctx, `SELECT `+workerCols+` FROM workers WHERE site_id=$1 AND kind='app'`, siteID))
}

func (c WorkerTx) Update(ctx context.Context, w Worker) (Worker, error) {
	return scanWorker(c.tx.QueryRow(ctx, `UPDATE workers SET name=$3, command=$4, directory=$5, processes=$6, stop_wait=$7, enabled=$8
		WHERE id=$1 AND site_id=$2 RETURNING `+workerCols,
		w.ID, c.siteID, w.Name, w.Command, w.Directory, w.Processes, w.StopWait, w.Enabled))
}

func (c WorkerTx) Delete(ctx context.Context, id int64) error {
	_, err := c.tx.Exec(ctx, `DELETE FROM workers WHERE id=$1 AND site_id=$2`, id, c.siteID)
	return err
}

// Enabled lists the site's enabled workers, as they go into its file.
func (c WorkerTx) Enabled(ctx context.Context) ([]Worker, error) {
	return queryWorkers(ctx, c.tx, `SELECT `+workerCols+` FROM workers WHERE site_id=$1 AND enabled ORDER BY id`, c.siteID)
}
