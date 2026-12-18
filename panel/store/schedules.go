package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Schedule makes backups of a site or a database on its own.
type Schedule struct {
	ID            int64      `json:"id"`
	UserID        int64      `json:"-"`
	SiteID        *int64     `json:"site_id"`
	DatabaseID    *int64     `json:"database_id"`
	Frequency     string     `json:"frequency"` // daily or weekly
	Weekday       int        `json:"weekday"`   // 0 is Sunday; weekly only
	Hour          int        `json:"hour"`      // UTC
	DestinationID *int64     `json:"destination_id"`
	Keep          int        `json:"keep"`
	LastRunAt     *time.Time `json:"last_run_at"`
	LastResult    string     `json:"last_result"`
	CreatedAt     time.Time  `json:"created_at"`
}

const scheduleCols = `id, user_id, site_id, database_id, frequency, weekday, hour, destination_id, keep, last_run_at, last_result, created_at`

func scanSchedule(row pgx.Row) (Schedule, error) {
	var s Schedule
	err := row.Scan(&s.ID, &s.UserID, &s.SiteID, &s.DatabaseID, &s.Frequency, &s.Weekday, &s.Hour, &s.DestinationID, &s.Keep,
		&s.LastRunAt, &s.LastResult, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// GetSchedule returns the schedule of a site, or of a database when siteID is
// nil.
func (s *Store) GetSchedule(ctx context.Context, userID int64, siteID, databaseID *int64) (Schedule, error) {
	return scanSchedule(s.db.QueryRow(ctx, `SELECT `+scheduleCols+` FROM backup_schedules
		WHERE user_id=$1 AND (site_id=$2 OR database_id=$3)`, userID, siteID, databaseID))
}

// SetSchedule creates or replaces the schedule of a site or a database. A
// changed schedule starts over: it doesn't catch up on slots before now.
func (s *Store) SetSchedule(ctx context.Context, userID int64, in Schedule) (Schedule, error) {
	conflict := "site_id"
	if in.SiteID == nil {
		conflict = "database_id"
	}
	return scanSchedule(s.db.QueryRow(ctx, `INSERT INTO backup_schedules(user_id, site_id, database_id, frequency, weekday, hour, destination_id, keep)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (`+conflict+`) DO UPDATE SET frequency=EXCLUDED.frequency, weekday=EXCLUDED.weekday, hour=EXCLUDED.hour,
			destination_id=EXCLUDED.destination_id, keep=EXCLUDED.keep, created_at=now(), last_result=''
		RETURNING `+scheduleCols, userID, in.SiteID, in.DatabaseID, in.Frequency, in.Weekday, in.Hour, in.DestinationID, in.Keep))
}

func (s *Store) DeleteSchedule(ctx context.Context, userID int64, siteID, databaseID *int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM backup_schedules WHERE user_id=$1 AND (site_id=$2 OR database_id=$3)`, userID, siteID, databaseID)
	return err
}

// AllSchedules lists every schedule, for the scheduler.
func (s *Store) AllSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.db.Query(ctx, `SELECT `+scheduleCols+` FROM backup_schedules ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Schedule{}
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, sc)
	}
	return list, rows.Err()
}

// MarkScheduleRun records that a schedule has had its turn for a slot, with
// what came of it. It returns false if another run already took the slot.
func (s *Store) MarkScheduleRun(ctx context.Context, id int64, slot time.Time, result string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE backup_schedules SET last_run_at=$2, last_result=$3
		WHERE id=$1 AND (last_run_at IS NULL OR last_run_at < $2)`, id, slot, result)
	return tag.RowsAffected() == 1, err
}

// SetScheduleResult replaces the note on a schedule's last run.
func (s *Store) SetScheduleResult(ctx context.Context, id int64, result string) error {
	_, err := s.db.Exec(ctx, `UPDATE backup_schedules SET last_result=$2 WHERE id=$1`, id, result)
	return err
}

// ExpiredScheduledBackups lists the ready scheduled backups of a site or a
// database in one storage beyond the newest keep, oldest first.
func (s *Store) ExpiredScheduledBackups(ctx context.Context, b Backup, keep int) ([]Backup, error) {
	return s.queryBackups(ctx, `SELECT `+backupCols+` FROM backups
		WHERE user_id=(SELECT user_id FROM backups WHERE id=$1) AND scheduled AND status='ready'
			AND kind=$2 AND site_id IS NOT DISTINCT FROM $3 AND database_id IS NOT DISTINCT FROM $4
			AND destination_id IS NOT DISTINCT FROM $5
		ORDER BY created_at DESC, id DESC OFFSET $6`, b.ID, b.Kind, b.SiteID, b.DatabaseID, b.DestinationID, keep)
}

// ScheduleForBackup returns the schedule of a backup's site or database.
func (s *Store) ScheduleForBackup(ctx context.Context, backupID int64) (Schedule, error) {
	return scanSchedule(s.db.QueryRow(ctx, `SELECT `+scheduleCols+` FROM backup_schedules sc
		WHERE EXISTS (SELECT 1 FROM backups b WHERE b.id=$1 AND b.user_id=sc.user_id
			AND (b.site_id=sc.site_id OR b.database_id=sc.database_id))`, backupID))
}
