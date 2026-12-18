package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/arman-arif/control-portal/panel/store"
	"github.com/arman-arif/control-portal/protocol"
)

const testSecret = "s3cretKEYvalue/abc+123"

func TestBackupStorage(t *testing.T) {
	srv := newTestServer(t, func(cfg *Config) {
		cfg.CheckStorage = func(_ context.Context, st protocol.S3Storage) error {
			if st.Bucket == "missing" {
				return errors.New("writing a test file failed: The specified bucket does not exist")
			}
			if st.SecretKey != testSecret {
				return errors.New("wrong secret")
			}
			return nil
		}
	})
	c := newClient(t, srv.URL)
	c.do("POST", "/api/auth/signup", credentials{"owner@example.com", "password123"}, nil)
	var created struct {
		Server  serverView  `json:"server"`
		Install installInfo `json:"install"`
	}
	c.do("POST", "/api/servers", map[string]string{"name": "Web 1"}, &created)
	sid := created.Server.ID
	token := created.Install.Command[strings.LastIndex(created.Install.Command, " ")+1:]
	_, secret := registerAgent(t, srv.URL, token)
	agent := connectAgent(t, srv.URL, secret)
	agent.send(t, protocol.TypeInventory, "", protocol.Inventory{Nginx: "1.24.0", PHP: []string{"8.3"}, MySQL: "8.0.46"})
	eventually(t, func() bool {
		var snap struct{ Inventory *protocol.Inventory }
		c.do("GET", fmt.Sprintf("/api/servers/%d/stats", sid), nil, &snap)
		return snap.Inventory != nil
	})

	dest := map[string]any{"name": "Wasabi", "endpoint": "s3.wasabisys.com", "secure": true, "region": "eu-central-1",
		"bucket": "keel-backups", "prefix": "/prod/", "access_key": "AKIAEXAMPLE", "secret_key": testSecret}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for key, val := range dest {
			m[key] = val
		}
		m[k] = v
		return m
	}
	for name, bad := range map[string]map[string]any{
		"no name": with("name", " "), "url endpoint": with("endpoint", "https://x"), "bad bucket": with("bucket", "A"), "no secret": with("secret_key", ""),
	} {
		if code := c.do("POST", "/api/storage-destinations", bad, nil); code != 400 {
			t.Errorf("%s = %d", name, code)
		}
	}
	if code := c.do("POST", "/api/storage-destinations/test", with("bucket", "missing"), nil); code != 422 {
		t.Fatalf("test of a missing bucket = %d", code)
	}
	if code := c.do("POST", "/api/storage-destinations/test", dest, nil); code != 200 {
		t.Fatalf("test = %d", code)
	}
	var d store.Destination
	if code := c.do("POST", "/api/storage-destinations", dest, &d); code != 201 || d.Prefix != "prod" || d.Bucket != "keel-backups" {
		t.Fatalf("create = %d %+v", code, d)
	}
	if code := c.do("POST", "/api/storage-destinations", dest, nil); code != 409 {
		t.Fatalf("same name = %d", code)
	}
	var raw json.RawMessage
	c.do("GET", "/api/storage-destinations", nil, &raw)
	if strings.Contains(string(raw), testSecret) || strings.Contains(string(raw), "secret") {
		t.Fatalf("the list shows the secret: %s", raw)
	}

	// A site backup to the bucket.
	var site siteResponse
	c.do("POST", fmt.Sprintf("/api/servers/%d/sites", sid), map[string]any{"domain": "example.com", "php_version": "8.3"}, &site)
	envID, _ := agent.readJob(t)
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	siteBackups := fmt.Sprintf("/api/sites/%d/backups", site.Site.ID)
	eventually(t, func() bool { return c.do("POST", siteBackups, map[string]any{"destination_id": 999}, nil) == 400 })
	var started struct {
		Backup store.Backup `json:"backup"`
		Job    store.Job    `json:"job"`
	}
	eventually(t, func() bool { return c.do("POST", siteBackups, map[string]any{"destination_id": d.ID}, &started) == 202 })
	if started.Backup.Storage != "s3" || started.Backup.DestinationID == nil || *started.Backup.DestinationID != d.ID {
		t.Fatalf("backup = %+v", started.Backup)
	}
	envID, job := agent.readJob(t)
	var p protocol.Backup
	json.Unmarshal(job.Params, &p)
	if p.Storage == nil || p.Storage.SecretKey != testSecret || p.Storage.Bucket != "keel-backups" || p.Storage.Prefix != "prod" || p.Storage.Validate(true) != nil {
		t.Fatalf("the agent got storage %+v", p.Storage)
	}
	manifest, _ := json.Marshal(protocol.BackupManifest{Format: protocol.BackupFormat, Kind: "site", Site: "example.com", Databases: []string{},
		Files: []protocol.BackupFile{{Name: "files.tar.gz", Size: 10, SHA256: "aa"}}})
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true, Result: manifest})
	var view siteBackupsView
	eventually(t, func() bool {
		c.do("GET", siteBackups, nil, &view)
		return len(view.Backups) == 1 && view.Backups[0].Status == store.BackupReady
	})

	// The job history keeps the bucket but never the secret.
	var history json.RawMessage
	c.do("GET", fmt.Sprintf("/api/servers/%d/jobs", sid), nil, &history)
	if strings.Contains(string(history), testSecret) || !strings.Contains(string(history), "keel-backups") {
		t.Fatalf("job history: %s", history)
	}

	// Storage that holds backups can't be removed.
	if code := c.do("DELETE", fmt.Sprintf("/api/storage-destinations/%d", d.ID), nil, nil); code != 409 {
		t.Fatalf("remove storage with backups = %d", code)
	}
	// Restoring and deleting reach the same bucket, with the secret.
	b := view.Backups[0]
	c.do("POST", fmt.Sprintf("/api/backups/%d/restore", b.ID), map[string]any{"confirm": "example.com", "files": true}, nil)
	envID, job = agent.readJob(t)
	var rp protocol.BackupRestore
	json.Unmarshal(job.Params, &rp)
	if rp.Storage == nil || rp.Storage.SecretKey != testSecret || rp.Location != b.Location {
		t.Fatalf("restore got %+v", rp)
	}
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	eventually(t, func() bool { return c.do("DELETE", fmt.Sprintf("/api/backups/%d", b.ID), nil, nil) == 202 })
	envID, job = agent.readJob(t)
	p = protocol.Backup{}
	json.Unmarshal(job.Params, &p)
	if job.Action != protocol.ActionBackupDelete || p.Storage == nil || p.Storage.SecretKey != testSecret || p.Location != b.Location {
		t.Fatalf("delete got %+v", p)
	}
	agent.send(t, protocol.TypeJobResult, envID, protocol.JobResult{OK: true})
	eventually(t, func() bool { return c.do("DELETE", fmt.Sprintf("/api/storage-destinations/%d", d.ID), nil, nil) == 204 })
}
