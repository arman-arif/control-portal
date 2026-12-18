package api

import (
	"testing"
	"time"

	"github.com/arman-arif/control-portal/panel/store"
)

func TestScheduleSlots(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	daily := store.Schedule{Frequency: "daily", Hour: 3, CreatedAt: at("2026-12-01 10:00")}
	// 2026-12-18 is a Friday (weekday 5).
	weekly := store.Schedule{Frequency: "weekly", Weekday: 1, Hour: 22, CreatedAt: at("2026-12-01 10:00")}

	for _, c := range []struct {
		sc       store.Schedule
		now, out string
	}{
		{daily, "2026-12-18 02:59", "2026-12-17 03:00"},
		{daily, "2026-12-18 03:00", "2026-12-18 03:00"},
		{daily, "2026-12-18 23:00", "2026-12-18 03:00"},
		{weekly, "2026-12-18 12:00", "2026-12-14 22:00"}, // last Monday
		{weekly, "2026-12-21 21:59", "2026-12-14 22:00"},
		{weekly, "2026-12-21 22:00", "2026-12-21 22:00"},
	} {
		if got := scheduleSlot(c.sc, at(c.now)); !got.Equal(at(c.out)) {
			t.Errorf("%s at %s: slot %s, want %s", c.sc.Frequency, c.now, got, c.out)
		}
	}

	// Not for a slot from before the schedule was set.
	fresh := daily
	fresh.CreatedAt = at("2026-12-18 10:00")
	if _, due := scheduleDue(fresh, at("2026-12-18 11:00")); due {
		t.Fatal("due for a slot before it was created")
	}
	if slot, due := scheduleDue(fresh, at("2026-12-19 03:30")); !due || !slot.Equal(at("2026-12-19 03:00")) {
		t.Fatalf("first slot: %s %v", slot, due)
	}
	// After three missed days, one run, for the latest slot only.
	last := at("2026-12-15 03:00")
	late := daily
	late.LastRunAt = &last
	if slot, due := scheduleDue(late, at("2026-12-18 09:00")); !due || !slot.Equal(at("2026-12-18 03:00")) {
		t.Fatalf("catch up: %s %v", slot, due)
	}
	ran := at("2026-12-18 03:00")
	late.LastRunAt = &ran
	if _, due := scheduleDue(late, at("2026-12-18 09:00")); due {
		t.Fatal("ran twice for one slot")
	}
	if next := nextScheduleRun(late, at("2026-12-18 09:00")); !next.Equal(at("2026-12-19 03:00")) {
		t.Fatalf("next run %s", next)
	}
	if next := nextScheduleRun(weekly, at("2026-12-22 01:00")); !next.Equal(at("2026-12-21 22:00")) {
		t.Fatalf("next weekly run while due %s", next)
	}
}
