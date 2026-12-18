package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// testStore opens a migrated store in a schema of its own, dropped afterwards.
func testStore(t *testing.T) *Store {
	t.Helper()
	dbURL := os.Getenv("KEEL_TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("KEEL_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("keel_test_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close(context.Background())
	})
	sep := "?"
	if strings.Contains(dbURL, "?") {
		sep = "&"
	}
	st, err := Open(ctx, dbURL+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

func testServer(t *testing.T, st *Store, userID int64, name string) int64 {
	t.Helper()
	srv, err := st.CreateServer(context.Background(), userID, name, []byte("token-"+name), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return srv.ID
}

func TestJobLifecycle(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	user, err := st.CreateUser(ctx, "owner@example.com", "hash")
	if err != nil {
		t.Fatal(err)
	}
	a, b := testServer(t, st, user.ID, "a"), testServer(t, st, user.ID, "b")

	if _, err := st.ClaimNextJob(ctx, a); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claim with nothing queued: %v", err)
	}
	first, err := st.CreateJob(ctx, user.ID, a, JobRef{}, "packages.refresh", nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != JobQueued || string(first.Params) != "{}" || first.StartedAt != nil {
		t.Fatalf("new job = %+v", first)
	}
	second, _ := st.CreateJob(ctx, user.ID, a, JobRef{}, "stack.install", json.RawMessage(`{"component":"redis"}`))
	other, _ := st.CreateJob(ctx, user.ID, b, JobRef{}, "packages.refresh", nil)

	// Oldest first, and only the server's own jobs.
	got, err := st.ClaimNextJob(ctx, a)
	if err != nil || got.ID != first.ID || got.Status != JobRunning || got.StartedAt == nil {
		t.Fatalf("claim = %+v, %v", got, err)
	}
	// A job that could not be sent goes back to the front of the queue.
	if err := st.RequeueJob(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ClaimNextJob(ctx, a); got.ID != first.ID || got.StartedAt == nil {
		t.Fatalf("after requeue, claim = %+v", got)
	}

	// Finishing a job that isn't running is refused, so a late or repeated
	// result can't overwrite the outcome.
	if _, err := st.FinishJob(ctx, second.ID, true, "", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finish a queued job: %v", err)
	}
	done, err := st.FinishJob(ctx, first.ID, true, "", json.RawMessage(`{"commit":"abc"}`))
	if err != nil || done.Status != JobSucceeded || done.FinishedAt == nil || string(done.Result) != `{"commit": "abc"}` {
		t.Fatalf("finish = %+v, %v", done, err)
	}
	if _, err := st.FinishJob(ctx, first.ID, false, "late", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finish twice: %v", err)
	}

	got, _ = st.ClaimNextJob(ctx, a)
	failed, err := st.FinishJob(ctx, got.ID, false, "apt-get failed", nil)
	if err != nil || failed.ID != second.ID || failed.Status != JobFailed || failed.Error != "apt-get failed" || failed.Result != nil {
		t.Fatalf("failed job = %+v, %v", failed, err)
	}

	// On panel start, jobs left running are failed; queued ones stay queued.
	st.ClaimNextJob(ctx, b)
	third, _ := st.CreateJob(ctx, user.ID, b, JobRef{}, "packages.refresh", nil)
	stale, err := st.FailRunningJobs(ctx, "the panel restarted")
	if err != nil || len(stale) != 1 || stale[0].ID != other.ID || stale[0].Error != "the panel restarted" {
		t.Fatalf("stale = %+v, %v", stale, err)
	}
	if j, _ := st.GetJob(ctx, user.ID, third.ID); j.Status != JobQueued {
		t.Fatalf("queued job was touched: %+v", j)
	}

	// History is newest first and scoped to the user.
	jobs, err := st.ListJobs(ctx, user.ID, a, 10)
	if err != nil || len(jobs) != 2 || jobs[0].ID != second.ID {
		t.Fatalf("list = %+v, %v", jobs, err)
	}
	if _, err := st.GetJob(ctx, user.ID+1, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another user's job: %v", err)
	}
}

func TestJobLogs(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	user, _ := st.CreateUser(ctx, "owner@example.com", "hash")
	job, _ := st.CreateJob(ctx, user.ID, testServer(t, st, user.ID, "a"), JobRef{}, "packages.refresh", nil)
	for _, text := range []string{"one\n", "two\n", "three\n"} {
		if err := st.AppendJobLog(ctx, job.ID, text); err != nil {
			t.Fatal(err)
		}
	}
	all, err := st.JobLogs(ctx, job.ID, 0, 1<<20)
	if err != nil || len(all) != 3 || all[0].Text != "one\n" {
		t.Fatalf("logs = %+v, %v", all, err)
	}
	// Followers ask for what came after the last line they have.
	if rest, _ := st.JobLogs(ctx, job.ID, all[0].ID, 1<<20); len(rest) != 2 || rest[0].Text != "two\n" {
		t.Fatalf("after first = %+v", rest)
	}
	// The byte limit stops after the line that reaches it.
	if some, _ := st.JobLogs(ctx, job.ID, 0, 4); len(some) != 1 {
		t.Fatalf("limited = %+v", some)
	}
}

// Two claims at once, as from two panel processes, never get the same job.
func TestClaimNextJobConcurrently(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	user, _ := st.CreateUser(ctx, "owner@example.com", "hash")
	server := testServer(t, st, user.ID, "a")
	for round := range 30 {
		if _, err := st.CreateJob(ctx, user.ID, server, JobRef{}, "packages.refresh", nil); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		claims := make([]Job, 2)
		errs := make([]error, 2)
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				claims[i], errs[i] = st.ClaimNextJob(ctx, server)
			}()
		}
		wg.Wait()
		won := 0
		var job Job
		for i := range 2 {
			switch {
			case errs[i] == nil:
				won++
				job = claims[i]
			case !errors.Is(errs[i], ErrNotFound):
				t.Fatalf("round %d: %v", round, errs[i])
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d claims got the job", round, won)
		}
		if _, err := st.FinishJob(ctx, job.ID, true, "", nil); err != nil {
			t.Fatal(err)
		}
	}
}
