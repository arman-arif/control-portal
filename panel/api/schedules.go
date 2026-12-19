package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

// scheduleSlot is the latest time, at or before now, that a schedule asks for.
func scheduleSlot(sc store.Schedule, now time.Time) time.Time {
	now = now.UTC()
	slot := time.Date(now.Year(), now.Month(), now.Day(), sc.Hour, 0, 0, 0, time.UTC)
	days := 1
	if sc.Frequency == "weekly" {
		days = 7
		slot = slot.AddDate(0, 0, -((int(now.Weekday()) - sc.Weekday + 7) % 7))
	}
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -days)
	}
	return slot
}

// scheduleDue reports whether a schedule should run now, and for which slot.
// It runs once for the latest slot it hasn't run for, so a panel that was
// down makes one backup when it comes back, not one per missed slot; and not
// for a slot from before the schedule was set.
func scheduleDue(sc store.Schedule, now time.Time) (time.Time, bool) {
	slot := scheduleSlot(sc, now)
	return slot, slot.After(sc.CreatedAt) && (sc.LastRunAt == nil || slot.After(*sc.LastRunAt))
}

// nextScheduleRun is when a schedule next makes a backup.
func nextScheduleRun(sc store.Schedule, now time.Time) time.Time {
	if slot, due := scheduleDue(sc, now); due {
		return slot
	}
	days := 1
	if sc.Frequency == "weekly" {
		days = 7
	}
	return scheduleSlot(sc, now).AddDate(0, 0, days)
}

// RunScheduler makes scheduled backups until ctx ends. Call it once, after
// Recover.
func (a *API) RunScheduler(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		a.runSchedules(ctx, time.Now())
		a.pruneAudit(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *API) runSchedules(ctx context.Context, now time.Time) {
	list, err := a.store.AllSchedules(ctx)
	if err != nil {
		log.Printf("listing backup schedules: %v", err)
		return
	}
	for _, sc := range list {
		slot, due := scheduleDue(sc, now)
		if !due {
			continue
		}
		// Taking the slot first means a backup that can't start isn't
		// retried every minute: it waits for the next slot.
		if took, err := a.store.MarkScheduleRun(ctx, sc.ID, slot, "starting"); err != nil || !took {
			if err != nil {
				log.Printf("backup schedule %d: %v", sc.ID, err)
			}
			continue
		}
		result := a.runSchedule(ctx, sc)
		if err := a.store.SetScheduleResult(ctx, sc.ID, result); err != nil {
			log.Printf("backup schedule %d: %v", sc.ID, err)
		}
	}
}

// runSchedule starts one scheduled backup and says what happened.
func (a *API) runSchedule(ctx context.Context, sc store.Schedule) string {
	var err error
	switch {
	case sc.SiteID != nil:
		var site store.Site
		if site, err = a.store.GetSite(ctx, sc.UserID, *sc.SiteID); err != nil {
			return "skipped: " + err.Error()
		}
		if !a.hub.Online(site.ServerID) {
			return "skipped: the server was offline"
		}
		nb, p, perr := a.siteBackupPlan(ctx, sc.UserID, site)
		if perr == nil {
			nb.Scheduled = true
			_, _, perr = a.makeBackup(ctx, sc.UserID, nb, p, sc.DestinationID)
		}
		err = perr
	default:
		var db store.Database
		if db, err = a.store.GetDatabase(ctx, sc.UserID, *sc.DatabaseID); err != nil {
			return "skipped: " + err.Error()
		}
		if !a.hub.Online(db.ServerID) {
			return "skipped: the server was offline"
		}
		nb, perr := a.databaseBackupPlan(ctx, sc.UserID, db)
		if perr == nil {
			nb.Scheduled = true
			_, _, perr = a.makeBackup(ctx, sc.UserID, nb, nil, sc.DestinationID)
		}
		err = perr
	}
	var r *backupRefusal
	switch {
	case errors.As(err, &r):
		return "skipped: " + r.msg
	case err != nil:
		log.Printf("backup schedule %d: %v", sc.ID, err)
		return "failed: " + err.Error()
	}
	return "started"
}

// scheduledBackupDone notes how a scheduled backup ended on its schedule and,
// after a success, deletes the oldest scheduled backups beyond the number to
// keep. Backups made by hand are never deleted.
func (a *API) scheduledBackupDone(ctx context.Context, b store.Backup) {
	sc, err := a.store.ScheduleForBackup(ctx, b.ID)
	if isNotFound(err) {
		return
	} else if err != nil {
		log.Printf("schedule of backup %d: %v", b.ID, err)
		return
	}
	if b.Status != store.BackupReady {
		a.store.SetScheduleResult(ctx, sc.ID, "the backup failed: "+b.Error)
		return
	}
	a.store.SetScheduleResult(ctx, sc.ID, "backed up")
	expired, err := a.store.ExpiredScheduledBackups(ctx, b, sc.Keep)
	if err != nil {
		log.Printf("finding expired backups after %d: %v", b.ID, err)
		return
	}
	for _, old := range expired {
		if err := a.expireBackup(ctx, sc.UserID, old); err != nil {
			log.Printf("deleting expired backup %d: %v", old.ID, err)
		}
	}
}

// expireBackup deletes an old scheduled backup. It runs inside the job
// runner's OnFinish, under the runner's lock, so it must not call Dispatch:
// the runner starts the queued delete job itself once OnFinish returns.
func (a *API) expireBackup(ctx context.Context, userID int64, b store.Backup) error {
	if b.Storage == "s3" {
		go func() {
			if err := a.deleteFromBucket(context.Background(), userID, b); err != nil {
				log.Printf("deleting expired backup %d: %v", b.ID, err)
			}
		}()
		return nil
	}
	_, _, err := a.store.StartBackupDelete(ctx, userID, b.ID, protocol.ActionBackupDelete, mustJSON(protocol.Backup{Location: b.Location}))
	return err
}

type scheduleView struct {
	*store.Schedule
	NextRun *time.Time `json:"next_run"`
}

func (a *API) viewSchedule(sc store.Schedule, err error) (scheduleView, error) {
	if isNotFound(err) {
		return scheduleView{}, nil
	} else if err != nil {
		return scheduleView{}, err
	}
	next := nextScheduleRun(sc, time.Now())
	return scheduleView{Schedule: &sc, NextRun: &next}, nil
}

type scheduleInput struct {
	Frequency     string `json:"frequency"` // off, daily or weekly
	Weekday       int    `json:"weekday"`
	Hour          int    `json:"hour"`
	DestinationID *int64 `json:"destination_id"`
	Keep          int    `json:"keep"`
}

func (a *API) handleGetSchedule(w http.ResponseWriter, r *http.Request) {
	siteID, dbID, ok := a.scheduleSubject(w, r)
	if !ok {
		return
	}
	sc, err := a.store.GetSchedule(r.Context(), userFrom(r).ID, siteID, dbID)
	v, err := a.viewSchedule(sc, err)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *API) handleSetSchedule(w http.ResponseWriter, r *http.Request) {
	siteID, dbID, ok := a.scheduleSubject(w, r)
	if !ok {
		return
	}
	var in scheduleInput
	if !readJSON(w, r, &in) {
		return
	}
	ctx, userID := r.Context(), userFrom(r).ID
	if in.Frequency == "off" {
		if err := a.store.DeleteSchedule(ctx, userID, siteID, dbID); err != nil {
			internalError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, scheduleView{})
		return
	}
	if in.Frequency != "daily" && in.Frequency != "weekly" {
		writeError(w, http.StatusBadRequest, "choose off, daily or weekly")
		return
	}
	if in.Hour < 0 || in.Hour > 23 || in.Weekday < 0 || in.Weekday > 6 {
		writeError(w, http.StatusBadRequest, "choose an hour from 0 to 23 and a day of the week")
		return
	}
	if in.Keep < 1 || in.Keep > 365 {
		writeError(w, http.StatusBadRequest, "keep from 1 to 365 backups")
		return
	}
	if in.DestinationID != nil {
		if _, err := a.store.GetDestination(ctx, userID, *in.DestinationID); isNotFound(err) {
			writeError(w, http.StatusBadRequest, "unknown backup storage")
			return
		} else if err != nil {
			internalError(w, err)
			return
		}
	}
	sc, err := a.store.SetSchedule(ctx, userID, store.Schedule{SiteID: siteID, DatabaseID: dbID, Frequency: in.Frequency,
		Weekday: in.Weekday, Hour: in.Hour, DestinationID: in.DestinationID, Keep: in.Keep})
	v, err := a.viewSchedule(sc, err)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// scheduleSubject reads whose schedule a request is about, from the
// /api/sites/{id}/... or /api/databases/{id}/... path.
func (a *API) scheduleSubject(w http.ResponseWriter, r *http.Request) (siteID, dbID *int64, ok bool) {
	if strings.HasPrefix(r.URL.Path, "/api/sites/") {
		site, ok := a.siteFromPath(w, r)
		return &site.ID, nil, ok
	}
	db, ok := a.databaseFromPath(w, r)
	return nil, &db.ID, ok
}
