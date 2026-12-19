package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Backup statuses. A backup is running until its job ends, then ready or
// failed; deleting while its delete job runs.
const (
	BackupRunning  = "running"
	BackupReady    = "ready"
	BackupFailed   = "failed"
	BackupDeleting = "deleting"
)

// ErrBackupPending means a backup of the same site or database is still
// being made.
var ErrBackupPending = errors.New("a backup is already being made")

type Backup struct {
	ID int64 `json:"id"`
	// ServerID is nil once the server was removed; only backups in a bucket
	// are kept then.
	ServerID   *int64   `json:"server_id"`
	Kind       string   `json:"kind"`
	SiteID     *int64   `json:"site_id"`
	DatabaseID *int64   `json:"database_id"`
	Label      string   `json:"label"`
	Databases  []string `json:"databases"`
	Storage    string   `json:"storage"`
	// DestinationID is the bucket of a backup whose Storage is s3.
	DestinationID *int64          `json:"destination_id"`
	Scheduled     bool            `json:"scheduled"`
	Location      string          `json:"location"`
	Status        string          `json:"status"`
	Size          int64           `json:"size"`
	Manifest      json.RawMessage `json:"manifest,omitempty"`
	Error         string          `json:"error"`
	JobID         *int64          `json:"job_id"`
	CreatedAt     time.Time       `json:"created_at"`
	FinishedAt    *time.Time      `json:"finished_at"`
	// The latest restore: its job, that job's status, and when a restore
	// last succeeded.
	RestoreJobID  *int64     `json:"restore_job_id"`
	RestoreStatus *string    `json:"restore_status"`
	RestoreError  *string    `json:"restore_error"`
	RestoredAt    *time.Time `json:"restored_at"`
}

// ErrRestorePending means the backup is being restored already.
var ErrRestorePending = errors.New("this backup is already being restored")

const backupCols = `id, server_id, kind, site_id, database_id, label, databases, storage, destination_id, scheduled, location, status, size, manifest, error, job_id, created_at, finished_at,
	restore_job_id, (SELECT j.status FROM jobs j WHERE j.id = restore_job_id), (SELECT j.error FROM jobs j WHERE j.id = restore_job_id), restored_at`

// restoreIdle is true while a backup isn't being restored.
const restoreIdle = `NOT EXISTS (SELECT 1 FROM jobs j WHERE j.id = restore_job_id AND j.status IN ('queued', 'running'))`

func scanBackup(row pgx.Row) (Backup, error) {
	var b Backup
	err := row.Scan(&b.ID, &b.ServerID, &b.Kind, &b.SiteID, &b.DatabaseID, &b.Label, &b.Databases, &b.Storage, &b.DestinationID, &b.Scheduled, &b.Location,
		&b.Status, &b.Size, &b.Manifest, &b.Error, &b.JobID, &b.CreatedAt, &b.FinishedAt,
		&b.RestoreJobID, &b.RestoreStatus, &b.RestoreError, &b.RestoredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	return b, err
}

func (s *Store) queryBackups(ctx context.Context, sql string, args ...any) ([]Backup, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	backups := []Backup{}
	for rows.Next() {
		b, err := scanBackup(rows)
		if err != nil {
			return nil, err
		}
		backups = append(backups, b)
	}
	return backups, rows.Err()
}

// NewBackup is a backup about to be made.
type NewBackup struct {
	ServerID   int64
	Kind       string
	SiteID     *int64
	DatabaseID *int64
	Label      string
	Databases  []string
	Location   string
	// DestinationID puts the backup in a bucket instead of on the server.
	DestinationID *int64
	// Scheduled backups are the only ones retention deletes.
	Scheduled bool
}

// CreateBackupJob records a backup and queues the job that makes it, in one
// transaction, so neither exists without the other.
func (s *Store) CreateBackupJob(ctx context.Context, userID int64, nb NewBackup, action string, params json.RawMessage) (Backup, Job, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Backup{}, Job{}, err
	}
	defer tx.Rollback(ctx)
	if nb.Databases == nil {
		nb.Databases = []string{}
	}
	storage := "local"
	if nb.DestinationID != nil {
		storage = "s3"
	}
	b, err := scanBackup(tx.QueryRow(ctx, `INSERT INTO backups(user_id, server_id, kind, site_id, database_id, label, databases, location, storage, destination_id, scheduled)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING `+backupCols,
		userID, nb.ServerID, nb.Kind, nb.SiteID, nb.DatabaseID, nb.Label, nb.Databases, nb.Location, storage, nb.DestinationID, nb.Scheduled))
	switch uniqueViolation(err) {
	case "backups_one_running_site_idx", "backups_one_running_database_idx":
		return Backup{}, Job{}, ErrBackupPending
	}
	if err != nil {
		return Backup{}, Job{}, err
	}
	job, err := scanJob(tx.QueryRow(ctx, `INSERT INTO jobs(user_id, server_id, backup_id, action, params, actor_id)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+jobCols, userID, nb.ServerID, b.ID, action, params, actorFrom(ctx)))
	if err != nil {
		return Backup{}, Job{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE backups SET job_id=$2 WHERE id=$1`, b.ID, job.ID); err != nil {
		return Backup{}, Job{}, err
	}
	b.JobID = &job.ID
	return b, job, tx.Commit(ctx)
}

func (s *Store) ListSiteBackups(ctx context.Context, userID, siteID int64, limit int) ([]Backup, error) {
	return s.queryBackups(ctx, `SELECT `+backupCols+` FROM backups WHERE user_id=$1 AND site_id=$2 ORDER BY id DESC LIMIT $3`, userID, siteID, limit)
}

func (s *Store) ListDatabaseBackups(ctx context.Context, userID, databaseID int64, limit int) ([]Backup, error) {
	return s.queryBackups(ctx, `SELECT `+backupCols+` FROM backups WHERE user_id=$1 AND database_id=$2 ORDER BY id DESC LIMIT $3`, userID, databaseID, limit)
}

// BackupByID reads a backup for the panel's own bookkeeping, of any user.
func (s *Store) BackupByID(ctx context.Context, id int64) (Backup, error) {
	return scanBackup(s.db.QueryRow(ctx, `SELECT `+backupCols+` FROM backups WHERE id=$1`, id))
}

func (s *Store) GetBackup(ctx context.Context, userID, id int64) (Backup, error) {
	return scanBackup(s.db.QueryRow(ctx, `SELECT `+backupCols+` FROM backups WHERE id=$1 AND user_id=$2`, id, userID))
}

// ListServerBackups lists every backup on a server, including those of sites
// and databases that have since been deleted.
func (s *Store) ListServerBackups(ctx context.Context, userID, serverID int64, limit int) ([]Backup, error) {
	return s.queryBackups(ctx, `SELECT `+backupCols+` FROM backups WHERE user_id=$1 AND server_id=$2 ORDER BY id DESC LIMIT $3`, userID, serverID, limit)
}

// BackupMade records the outcome of a backup's job. size and manifest come
// from the agent and are only stored for a backup that succeeded.
func (s *Store) BackupMade(ctx context.Context, id int64, ok bool, errMsg string, size int64, manifest json.RawMessage) error {
	status := BackupReady
	if !ok {
		status, size, manifest = BackupFailed, 0, nil
	}
	_, err := s.db.Exec(ctx, `UPDATE backups SET status=$2, error=$3, size=$4, manifest=$5, finished_at=now()
		WHERE id=$1 AND status='running'`, id, status, errMsg, size, manifest)
	return err
}

// StartBackupDelete marks a backup as being deleted and queues the job that
// deletes it. A backup that is still being made or being restored can't be
// deleted.
func (s *Store) StartBackupDelete(ctx context.Context, userID, id int64, action string, params json.RawMessage) (Backup, Job, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Backup{}, Job{}, err
	}
	defer tx.Rollback(ctx)
	b, err := scanBackup(tx.QueryRow(ctx, `UPDATE backups SET status='deleting', error=''
		WHERE id=$1 AND user_id=$2 AND status IN ('ready', 'failed') AND `+restoreIdle+` RETURNING `+backupCols, id, userID))
	if err != nil {
		return Backup{}, Job{}, err
	}
	job, err := scanJob(tx.QueryRow(ctx, `INSERT INTO jobs(user_id, server_id, backup_id, action, params, actor_id)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+jobCols, userID, b.ServerID, b.ID, action, params, actorFrom(ctx)))
	if err != nil {
		return Backup{}, Job{}, err
	}
	return b, job, tx.Commit(ctx)
}

// StartRestore queues the job that restores a ready backup and records it as
// the backup's latest restore. It returns ErrRestorePending while an earlier
// restore of the backup hasn't finished, and ErrNotFound for a backup that
// isn't ready.
func (s *Store) StartRestore(ctx context.Context, userID, id int64, action string, params json.RawMessage) (Backup, Job, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Backup{}, Job{}, err
	}
	defer tx.Rollback(ctx)
	var idle bool
	err = tx.QueryRow(ctx, `SELECT `+restoreIdle+` FROM backups WHERE id=$1 AND user_id=$2 AND status='ready' FOR UPDATE`, id, userID).Scan(&idle)
	if errors.Is(err, pgx.ErrNoRows) {
		return Backup{}, Job{}, ErrNotFound
	} else if err != nil {
		return Backup{}, Job{}, err
	}
	if !idle {
		return Backup{}, Job{}, ErrRestorePending
	}
	var serverID int64
	if err := tx.QueryRow(ctx, `SELECT server_id FROM backups WHERE id=$1`, id).Scan(&serverID); err != nil {
		return Backup{}, Job{}, err
	}
	job, err := scanJob(tx.QueryRow(ctx, `INSERT INTO jobs(user_id, server_id, backup_id, action, params, actor_id)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+jobCols, userID, serverID, id, action, params, actorFrom(ctx)))
	if err != nil {
		return Backup{}, Job{}, err
	}
	b, err := scanBackup(tx.QueryRow(ctx, `UPDATE backups SET restore_job_id=$2 WHERE id=$1 RETURNING `+backupCols, id, job.ID))
	if err != nil {
		return Backup{}, Job{}, err
	}
	return b, job, tx.Commit(ctx)
}

// RestoreFinished records a successful restore.
func (s *Store) RestoreFinished(ctx context.Context, id int64, ok bool) error {
	if !ok {
		return nil
	}
	_, err := s.db.Exec(ctx, `UPDATE backups SET restored_at=now() WHERE id=$1`, id)
	return err
}

// MarkBackupDeleting marks a backup in a bucket as being deleted, for the
// panel to delete its objects itself.
func (s *Store) MarkBackupDeleting(ctx context.Context, userID, id int64) (Backup, error) {
	return scanBackup(s.db.QueryRow(ctx, `UPDATE backups SET status='deleting', error=''
		WHERE id=$1 AND user_id=$2 AND status IN ('ready', 'failed') AND `+restoreIdle+` RETURNING `+backupCols, id, userID))
}

// ListDestinationBackups lists the backups in a bucket, including those whose
// server was removed.
func (s *Store) ListDestinationBackups(ctx context.Context, userID, destinationID int64, limit int) ([]Backup, error) {
	return s.queryBackups(ctx, `SELECT `+backupCols+` FROM backups WHERE user_id=$1 AND destination_id=$2 ORDER BY id DESC LIMIT $3`, userID, destinationID, limit)
}

// BackupDeleteFailed puts a backup back as it was when deleting it failed,
// with the reason.
func (s *Store) BackupDeleteFailed(ctx context.Context, id int64, errMsg string) error {
	_, err := s.db.Exec(ctx, `UPDATE backups SET status=CASE WHEN manifest IS NULL THEN 'failed' ELSE 'ready' END, error=$2
		WHERE id=$1 AND status='deleting'`, id, errMsg)
	return err
}

func (s *Store) DeleteBackupRow(ctx context.Context, id int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM backups WHERE id=$1`, id)
	return err
}

// SiteBackupDatabases returns the databases backed up with a site.
func (s *Store) SiteBackupDatabases(ctx context.Context, userID, siteID int64) ([]Database, error) {
	rows, err := s.db.Query(ctx, `SELECT `+databaseCols+` FROM site_backup_databases sb
		JOIN databases d ON d.id = sb.database_id
		JOIN sites s ON s.id = sb.site_id
		WHERE sb.site_id=$1 AND s.user_id=$2 ORDER BY d.name`, siteID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dbs := []Database{}
	for rows.Next() {
		d, err := scanDatabase(rows)
		if err != nil {
			return nil, err
		}
		dbs = append(dbs, d)
	}
	return dbs, rows.Err()
}

// SetSiteBackupDatabases replaces the databases backed up with a site. Each
// must be a database of the user's on the site's server, or ErrNotFound.
func (s *Store) SetSiteBackupDatabases(ctx context.Context, userID, siteID int64, databaseIDs []int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var serverID int64
	if err := tx.QueryRow(ctx, `SELECT server_id FROM sites WHERE id=$1 AND user_id=$2`, siteID, userID).Scan(&serverID); errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM site_backup_databases WHERE site_id=$1`, siteID); err != nil {
		return err
	}
	for _, id := range databaseIDs {
		tag, err := tx.Exec(ctx, `INSERT INTO site_backup_databases(site_id, database_id)
			SELECT $1, id FROM databases WHERE id=$2 AND server_id=$3 AND user_id=$4 ON CONFLICT DO NOTHING`, siteID, id, serverID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var dup bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM site_backup_databases WHERE site_id=$1 AND database_id=$2)`, siteID, id).Scan(&dup); err != nil {
				return err
			}
			if !dup {
				return ErrNotFound
			}
		}
	}
	return tx.Commit(ctx)
}
