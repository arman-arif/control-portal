package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/arman-arif/control-portal/protocol"
)

// backupFiles is where one backup's files are: a folder under backupRoot on
// this server, or a key prefix in an S3-compatible bucket.
type backupFiles interface {
	// prepare makes room for a new backup.
	prepare(ctx context.Context) error
	// create starts a new file; it is complete once Close returns nil.
	create(ctx context.Context, name string) (io.WriteCloser, error)
	open(ctx context.Context, name string) (io.ReadCloser, error)
	// remove deletes the whole backup.
	remove(ctx context.Context, out io.Writer) error
	// local reports whether the files are on this server's disk.
	local() bool
	String() string
}

// openBackupFiles finds the files of the backup at a checked location.
var openBackupFiles = func(st *protocol.S3Storage, location string) (backupFiles, error) {
	if st == nil {
		return localFiles{dir: filepath.Join(rooted(backupRoot), filepath.FromSlash(location)), shown: backupRoot + "/" + location}, nil
	}
	if err := st.Validate(true); err != nil {
		return nil, err
	}
	lookup := minio.BucketLookupAuto
	if st.PathStyle {
		lookup = minio.BucketLookupPath
	}
	c, err := minio.New(st.Endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(st.AccessKey, st.SecretKey, ""),
		Secure:       st.Secure,
		Region:       st.Region,
		BucketLookup: lookup,
	})
	if err != nil {
		return nil, err
	}
	return s3Files{c: c, st: *st, location: location}, nil
}

type localFiles struct {
	dir   string // with sysRoot
	shown string // without
}

func (l localFiles) local() bool    { return true }
func (l localFiles) String() string { return l.shown }

func (l localFiles) prepare(context.Context) error { return makeBackupDir(l.dir) }

// create writes to a temporary name and renames on Close, so a file is
// never seen half written.
func (l localFiles) create(_ context.Context, name string) (io.WriteCloser, error) {
	path := filepath.Join(l.dir, name)
	f, err := os.OpenFile(path+".part", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &localWriter{f: f, path: path}, nil
}

type localWriter struct {
	f    *os.File
	path string
}

func (w *localWriter) Write(p []byte) (int, error) { return w.f.Write(p) }

func (w *localWriter) Close() error {
	err := w.f.Sync()
	if cerr := w.f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(w.f.Name())
		return err
	}
	return os.Rename(w.f.Name(), w.path)
}

func (l localFiles) open(_ context.Context, name string) (io.ReadCloser, error) {
	f, err := os.Open(filepath.Join(l.dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	return f, err
}

// remove deletes the backup folder, then the folders above it that it leaves
// empty, but never the backup root.
func (l localFiles) remove(_ context.Context, out io.Writer) error {
	root := rooted(backupRoot)
	info, err := os.Lstat(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(out, "already gone")
		return nil
	} else if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a backup folder", l.shown)
	}
	if err := os.RemoveAll(l.dir); err != nil {
		return err
	}
	for parent := filepath.Dir(l.dir); parent != root && strings.HasPrefix(parent, root+"/"); parent = filepath.Dir(parent) {
		if os.Remove(parent) != nil { // not empty
			break
		}
	}
	return nil
}

// S3 uploads stream in parts of this size, at most this many at once, which
// bounds the agent's memory during a backup.
const (
	s3PartSize = 16 << 20
	s3Threads  = 2
)

type s3Files struct {
	c        *minio.Client
	st       protocol.S3Storage
	location string
}

func (s s3Files) local() bool { return false }
func (s s3Files) String() string {
	return "s3://" + s.st.Bucket + "/" + strings.TrimSuffix(s.st.Key(s.location, ""), "/")
}

// prepare makes sure the bucket is reachable before anything is archived,
// and gives up soon on an endpoint that doesn't answer.
func (s s3Files) prepare(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ok, err := s.c.BucketExists(ctx, s.st.Bucket)
	if err != nil {
		return fmt.Errorf("reaching the bucket %s at %s: %w", s.st.Bucket, s.st.Endpoint, err)
	}
	if !ok {
		return fmt.Errorf("the bucket %s doesn't exist at %s", s.st.Bucket, s.st.Endpoint)
	}
	return nil
}

func (s s3Files) create(ctx context.Context, name string) (io.WriteCloser, error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := s.c.PutObject(ctx, s.st.Bucket, s.st.Key(s.location, name), pr, -1, minio.PutObjectOptions{
			PartSize: s3PartSize, NumThreads: s3Threads, ContentType: "application/octet-stream",
		})
		pr.CloseWithError(err)
		done <- err
	}()
	return &s3Writer{pw: pw, done: done}, nil
}

type s3Writer struct {
	pw   *io.PipeWriter
	done chan error
}

func (w *s3Writer) Write(p []byte) (int, error) { return w.pw.Write(p) }

func (w *s3Writer) Close() error {
	w.pw.Close()
	return <-w.done
}

func (s s3Files) open(ctx context.Context, name string) (io.ReadCloser, error) {
	obj, err := s.c.GetObject(ctx, s.st.Bucket, s.st.Key(s.location, name), minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
		}
		return nil, err
	}
	return obj, nil
}

// remove deletes every object under the backup's own prefix, which ends in
// the backup's folder name, so nothing else in the bucket can match.
func (s s3Files) remove(ctx context.Context, out io.Writer) error {
	prefix := s.st.Key(s.location, "")
	n := 0
	for obj := range s.c.ListObjects(ctx, s.st.Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			return obj.Err
		}
		if err := s.c.RemoveObject(ctx, s.st.Bucket, obj.Key, minio.RemoveObjectOptions{}); err != nil {
			return err
		}
		n++
	}
	fmt.Fprintf(out, "removed %d objects\n", n)
	return nil
}
