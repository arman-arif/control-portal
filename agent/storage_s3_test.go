package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// testS3 is the bucket named by KEEL_TEST_S3_ENDPOINT, _BUCKET, _ACCESS_KEY
// and _SECRET_KEY (path-style, HTTP unless KEEL_TEST_S3_SECURE is set), such
// as the one `scripts/lxc-dev.sh s3` makes. Tests skip without it.
func testS3(t *testing.T) protocol.S3Storage {
	t.Helper()
	st := protocol.S3Storage{
		Endpoint: os.Getenv("KEEL_TEST_S3_ENDPOINT"), Bucket: os.Getenv("KEEL_TEST_S3_BUCKET"),
		AccessKey: os.Getenv("KEEL_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("KEEL_TEST_S3_SECRET_KEY"),
		Secure: os.Getenv("KEEL_TEST_S3_SECURE") != "", PathStyle: true,
		Prefix: fmt.Sprintf("keel-test/%d", time.Now().UnixNano()),
	}
	if st.Endpoint == "" {
		t.Skip("KEEL_TEST_S3_ENDPOINT not set")
	}
	return st
}

func TestS3FilesRoundTrip(t *testing.T) {
	st := testS3(t)
	ctx := context.Background()
	now := time.Now()
	a := protocol.BackupLocation(1, protocol.BackupKindSite, "example.com", now, "0000000a")
	b := protocol.BackupLocation(1, protocol.BackupKindSite, "example.com", now, "0000000b")
	fa, err := openBackupFiles(&st, a)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := openBackupFiles(&st, b)
	t.Cleanup(func() { fa.remove(ctx, io.Discard); fb.remove(ctx, io.Discard) })
	if err := fa.prepare(ctx); err != nil {
		t.Fatal(err)
	}
	// Bigger than one part, so it goes up in several.
	big := strings.Repeat("0123456789abcdef", (s3PartSize+1000)/16)
	for _, f := range []backupFiles{fa, fb} {
		w, err := f.create(ctx, "files.tar.gz")
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, big)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	r, err := fa.open(ctx, "files.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if string(got) != big {
		t.Fatalf("read back %d bytes, wrote %d", len(got), len(big))
	}
	if _, err := fa.open(ctx, "manifest.json"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing object: %v", err)
	}
	// Removing a backup leaves the one next to it.
	if err := fa.remove(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := fa.open(ctx, "files.tar.gz"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("after remove: %v", err)
	}
	if r, err := fb.open(ctx, "files.tar.gz"); err != nil {
		t.Fatalf("the other backup went too: %v", err)
	} else {
		r.Close()
	}
}

func TestS3FilesMissingBucket(t *testing.T) {
	st := testS3(t)
	st.Bucket = "no-such-bucket-keel"
	f, err := openBackupFiles(&st, protocol.BackupLocation(1, protocol.BackupKindDatabase, "shop", time.Now(), "0000000a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "doesn't exist") {
		t.Fatalf("prepare = %v", err)
	}
}
