package store

import (
	"context"
	"testing"
	"time"
)

func TestAuditAndJobActors(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	owner, _ := st.CreateUser(ctx, "owner@example.com", "hash")
	other, _ := st.CreateUser(ctx, "other@example.com", "hash")
	server := testServer(t, st, owner.ID, "a")

	// Jobs record who started them, through the context.
	job, err := st.CreateJob(WithActor(ctx, owner.ID), owner.ID, server, JobRef{}, "service.restart", nil)
	if err != nil || job.ActorID == nil || *job.ActorID != owner.ID || job.Actor != "owner@example.com" {
		t.Fatalf("job %+v %v", job, err)
	}
	if job, _ := st.CreateJob(ctx, owner.ID, server, JobRef{}, "service.restart", nil); job.ActorID != nil || job.Actor != "" {
		t.Fatalf("panel job has actor %+v", job)
	}
	if err := st.RecordJob(WithActor(ctx, owner.ID), owner.ID, server, JobRef{}, "firewall.change", []byte(`{}`), true, ""); err != nil {
		t.Fatal(err)
	}
	jobs, _ := st.ListJobs(ctx, owner.ID, server, 10)
	if jobs[0].Action != "firewall.change" || jobs[0].Actor != "owner@example.com" {
		t.Fatalf("recorded job %+v", jobs[0])
	}

	// Entries list newest first, per account, filtered and paged.
	for i, e := range []AuditEntry{
		{AccountID: owner.ID, ActorID: &owner.ID, ActorEmail: owner.Email, Action: "auth.login", Status: 200},
		{AccountID: owner.ID, ActorID: &owner.ID, ActorEmail: owner.Email, Action: "POST /api/servers", Target: map[string]string{"id": "1"}, Status: 201},
		{AccountID: other.ID, ActorID: &other.ID, ActorEmail: other.Email, Action: "auth.login", Status: 200},
	} {
		if err := st.AddAudit(ctx, e); err != nil {
			t.Fatal(i, err)
		}
	}
	list, err := st.ListAudit(ctx, owner.ID, AuditFilter{})
	if err != nil || len(list) != 2 || list[0].Action != "POST /api/servers" || list[0].Target["id"] != "1" || list[1].Action != "auth.login" {
		t.Fatalf("list %+v %v", list, err)
	}
	if page, _ := st.ListAudit(ctx, owner.ID, AuditFilter{Before: list[0].ID}); len(page) != 1 || page[0].ID != list[1].ID {
		t.Fatalf("page %+v", page)
	}
	if mine, _ := st.ListAudit(ctx, owner.ID, AuditFilter{ActorID: other.ID}); len(mine) != 0 {
		t.Fatalf("another account's actor: %+v", mine)
	}
	actors, _ := st.AuditActors(ctx, owner.ID)
	if len(actors) != 1 || actors[0].ActorEmail != owner.Email {
		t.Fatalf("actors %+v", actors)
	}

	// Pruning removes what is older than the cutoff.
	if n, err := st.PruneAudit(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("prune old = %d %v", n, err)
	}
	if n, _ := st.PruneAudit(ctx, time.Now().Add(time.Hour)); n != 3 {
		t.Fatalf("prune all = %d", n)
	}
}
