package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// memFiles stands in for an S3 bucket: off the server, keyed by location.
type memFiles struct {
	mu       *sync.Mutex
	objects  map[string][]byte
	location string
}

func (m memFiles) local() bool                   { return false }
func (m memFiles) String() string                { return "mem://" + m.location }
func (m memFiles) prepare(context.Context) error { return nil }

func (m memFiles) create(_ context.Context, name string) (io.WriteCloser, error) {
	return &memWriter{m: m, key: m.location + "/" + name}, nil
}

type memWriter struct {
	m   memFiles
	key string
	buf bytes.Buffer
}

func (w *memWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *memWriter) Close() error {
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	w.m.objects[w.key] = w.buf.Bytes()
	return nil
}

func (m memFiles) open(_ context.Context, name string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[m.location+"/"+name]
	if !ok {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m memFiles) remove(context.Context, io.Writer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.objects {
		if strings.HasPrefix(k, m.location+"/") {
			delete(m.objects, k)
		}
	}
	return nil
}

func TestBackupToRemoteStorage(t *testing.T) {
	root, site := fakeBackupSystem(t)
	bucket := map[string][]byte{}
	mu := &sync.Mutex{}
	old := openBackupFiles
	t.Cleanup(func() { openBackupFiles = old })
	openBackupFiles = func(st *protocol.S3Storage, location string) (backupFiles, error) {
		if st == nil {
			return old(nil, location)
		}
		return memFiles{mu: mu, objects: bucket, location: location}, nil
	}
	// Remote backups don't need room on the server.
	freeSpace = func(string) (int64, error) { return 0, nil }
	storage := &protocol.S3Storage{Endpoint: "s3.example.com", Bucket: "backups", AccessKey: "key", SecretKey: "secret"}
	loc := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, time.Now(), "00c0ffee")
	var logs logCapture
	m, res := makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc, Site: &site, Databases: []string{"shop"}, Storage: storage})
	if !res.OK {
		t.Fatalf("%+v\n%s", res, logs.text.String())
	}
	keys := []string{}
	for k := range bucket {
		keys = append(keys, strings.TrimPrefix(k, loc+"/"))
	}
	sort.Strings(keys)
	if strings.Join(keys, " ") != "db-shop.sql.gz files.tar.gz manifest.json" || len(m.Files) != 2 {
		t.Fatalf("objects = %v", keys)
	}
	if _, err := os.Stat(root + backupRoot + "/" + loc); !os.IsNotExist(err) {
		t.Fatal("a remote backup was written to the server's disk")
	}

	// Restore from it: the site's files come back from the bucket.
	_, site, _, _, _ = fakeRestoreFrom(t, root, site)
	write(t, root+site.Dir()+"/public/index.php", "<?php echo 'changed';\n")
	res2, log := runRestore(t, protocol.BackupRestore{Location: loc, Storage: storage, Site: &site})
	if !res2.OK {
		t.Fatalf("%+v\n%s", res2, log)
	}
	if b, _ := os.ReadFile(root + site.Dir() + "/public/index.php"); string(b) != "<?php echo 'hi';\n" {
		t.Fatalf("restored %q", b)
	}

	// A failed remote backup leaves no objects behind.
	loc2 := protocol.BackupLocation(3, protocol.BackupKindSite, site.Domain, time.Now(), "00c0fff0")
	_, res = makeBackup(context.Background(), logs.send, "j1", protocol.Backup{Location: loc2, Site: &site, Databases: []string{"broken"}, Storage: storage})
	if res.OK {
		t.Fatal("broken database backed up")
	}
	for k := range bucket {
		if strings.HasPrefix(k, loc2) {
			t.Fatalf("left %s", k)
		}
	}
}
