package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// backupRoot holds local backups: root only, outside every site's home, so a
// site user can neither read other sites' backups nor plant files in its own.
const backupRoot = "/var/backups/keel"

// backupHeadroom is kept free on top of a backup's estimated size, so a
// backup never fills the disk that MySQL and the sites write to.
const backupHeadroom = 256 << 20

// Commands a backup runs, replaceable in tests.
var (
	// siteArchiveCommand writes a gzipped tar of the site folder to stdout. It
	// runs as the site user, so it reads only what the site can read.
	siteArchiveCommand = func(ctx context.Context, s protocol.Site) (*exec.Cmd, error) {
		cmd, err := siteUserCommand(ctx, s, "tar", "--create", "--gzip", "--file=-",
			"--directory="+rooted(s.Dir()), "--warning=no-file-changed", ".")
		if err != nil {
			return nil, err
		}
		cmd.Dir = rooted(s.HomeDir())
		cmd.Env = userEnv(s)
		return cmd, nil
	}
	// databaseDumpCommand writes a database's SQL to stdout, as database root
	// over the socket. Without --databases the dump has no CREATE DATABASE or
	// USE, so it can be loaded into any database.
	databaseDumpCommand = func(ctx context.Context, name string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "mysqldump", "--protocol=socket", "--user=root",
			"--single-transaction", "--quick", "--routines", "--triggers", "--events",
			"--no-tablespaces", "--default-character-set=utf8mb4", name)
		cmd.Env = commandEnv()
		return cmd
	}
	// databaseSizes reports the data size of each database, for the free
	// space check.
	databaseSizes = func(ctx context.Context, names []string) (int64, error) {
		if len(names) == 0 {
			return 0, nil
		}
		// The names passed protocol.ValidateDBName, so they need no escaping.
		out, err := runMySQL(ctx, io.Discard, "SELECT COALESCE(SUM(data_length + index_length), 0) FROM information_schema.tables WHERE table_schema IN ('"+
			strings.Join(names, "', '")+"');\n")
		if err != nil {
			return 0, err
		}
		return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	}
	freeSpace = func(path string) (int64, error) {
		var fs syscall.Statfs_t
		if err := syscall.Statfs(path, &fs); err != nil {
			return 0, err
		}
		return int64(fs.Bavail) * int64(fs.Bsize), nil
	}
)

func runBackupJob(ctx context.Context, send sendFunc, id string, job protocol.Job) protocol.JobResult {
	var b protocol.Backup
	if err := json.Unmarshal(job.Params, &b); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if job.Action == protocol.ActionBackupDelete {
		if _, _, err := protocol.ParseBackupLocation(b.Location); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
		return runSteps(ctx, send, id, []step{{title: "delete the backup " + b.Location, fn: func(_ context.Context, out io.Writer) error {
			return deleteBackup(out, b.Location)
		}}})
	}
	if err := b.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	if len(b.Databases) > 0 {
		inv, err := collectInventory(ctx)
		if err != nil {
			return protocol.JobResult{Error: "checking installed packages: " + err.Error()}
		}
		if inv.MySQL == "" && inv.MariaDB == "" {
			return protocol.JobResult{Error: "neither MySQL nor MariaDB is installed, so the databases can't be backed up"}
		}
	}
	m, res := makeBackup(ctx, send, id, b)
	if !res.OK {
		return res
	}
	if res.Result, _ = json.Marshal(m); len(res.Result) > protocol.MaxJobResult {
		res.Result = nil
	}
	return res
}

// makeBackup writes a backup into its own new folder, and removes the folder
// again if anything fails, so a backup is either complete with its manifest
// or gone.
func makeBackup(ctx context.Context, send sendFunc, id string, b protocol.Backup) (protocol.BackupManifest, protocol.JobResult) {
	kind, _, _ := protocol.ParseBackupLocation(b.Location)
	m := protocol.BackupManifest{Format: protocol.BackupFormat, Kind: kind, Databases: b.Databases, Files: []protocol.BackupFile{}, Agent: version}
	if m.Databases == nil {
		m.Databases = []string{}
	}
	if b.Site != nil {
		m.Site = b.Site.Domain
	}
	dir := filepath.Join(rooted(backupRoot), filepath.FromSlash(b.Location))
	created := false
	steps := []step{{title: "check free space", fn: func(ctx context.Context, out io.Writer) error {
		return checkBackupSpace(ctx, out, b)
	}}, {title: "make " + backupRoot + "/" + b.Location, fn: func(context.Context, io.Writer) error {
		if err := makeBackupDir(dir); err != nil {
			return err
		}
		created = true
		return nil
	}}}
	if b.Site != nil {
		s := *b.Site
		steps = append(steps, step{title: "archive " + s.Dir(), fn: func(ctx context.Context, out io.Writer) error {
			f, err := archiveSite(ctx, out, s, filepath.Join(dir, protocol.BackupFilesArchive))
			if err == nil {
				m.Files = append(m.Files, f)
				fmt.Fprintf(out, "%s: %s\n", f.Name, formatBytes(f.Size))
			}
			return err
		}})
	}
	for _, db := range b.Databases {
		steps = append(steps, step{title: "dump the database " + db, fn: func(ctx context.Context, out io.Writer) error {
			f, err := dumpDatabase(ctx, out, db, filepath.Join(dir, protocol.BackupDumpName(db)))
			if err == nil {
				m.Files = append(m.Files, f)
				fmt.Fprintf(out, "%s: %s\n", f.Name, formatBytes(f.Size))
			}
			return err
		}})
	}
	steps = append(steps, step{title: "write the manifest", fn: func(context.Context, io.Writer) error {
		m.Created = time.Now().UTC()
		data, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		return writeFileAtomic(filepath.Join(dir, "manifest.json"), append(data, '\n'))
	}})
	res := runSteps(ctx, send, id, steps)
	if !res.OK && created {
		os.RemoveAll(dir)
	}
	return m, res
}

// checkBackupSpace refuses a local backup that might not fit. It counts the
// uncompressed size, which is more than the backup takes, so it errs on the
// side of keeping the disk usable.
func checkBackupSpace(ctx context.Context, out io.Writer, b protocol.Backup) error {
	var need int64
	if b.Site != nil {
		n, err := treeSize(rooted(b.Site.Dir()))
		if err != nil {
			return fmt.Errorf("measuring %s: %w", b.Site.Dir(), err)
		}
		need += n
	}
	n, err := databaseSizes(ctx, b.Databases)
	if err != nil {
		return fmt.Errorf("measuring the databases: %w", err)
	}
	need += n
	root := rooted(backupRoot)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	free, err := freeSpace(root)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "up to %s to back up, %s free\n", formatBytes(need), formatBytes(free))
	if free < need+backupHeadroom {
		return fmt.Errorf("not enough free disk space: the backup can take up to %s and %s is free", formatBytes(need), formatBytes(free))
	}
	return nil
}

// treeSize adds up the sizes of the regular files below dir, without
// following symlinks.
func treeSize(dir string) (int64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n, err
}

// makeBackupDir creates a backup's folder, root only. The backup root must
// be a real directory, never a symlink somewhere else.
func makeBackupDir(dir string) error {
	root := rooted(backupRoot)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(root); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", backupRoot)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return errors.New("a backup with this name already exists")
		}
		return err
	}
	return nil
}

// hashedFile writes a backup file and keeps its size and SHA-256.
type hashedFile struct {
	f    *os.File
	h    hash.Hash
	n    int64
	name string
}

func createHashed(path string) (*hashedFile, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &hashedFile{f: f, h: sha256.New(), name: filepath.Base(path)}, nil
}

func (w *hashedFile) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	w.h.Write(p[:n])
	w.n += int64(n)
	return n, err
}

func (w *hashedFile) finish() (protocol.BackupFile, error) {
	err := w.f.Sync()
	if cerr := w.f.Close(); err == nil {
		err = cerr
	}
	return protocol.BackupFile{Name: w.name, Size: w.n, SHA256: hex.EncodeToString(w.h.Sum(nil))}, err
}

func archiveSite(ctx context.Context, out io.Writer, s protocol.Site, path string) (protocol.BackupFile, error) {
	cmd, err := siteArchiveCommand(ctx, s)
	if err != nil {
		return protocol.BackupFile{}, err
	}
	w, err := createHashed(path)
	if err != nil {
		return protocol.BackupFile{}, err
	}
	stderr := &firstLine{w: out, prefix: "tar: "}
	cmd.Stdout, cmd.Stderr = w, stderr
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		// GNU tar exits with 1 when files changed while it read them: the
		// archive is complete, with those files as they were at some point.
		fmt.Fprintln(out, "some files changed while they were archived")
		err = nil
	}
	f, ferr := w.finish()
	if err != nil {
		// A file the site user can't read fails the whole backup: a backup
		// that silently lacks files would be worse.
		return f, stderr.wrap(err)
	}
	return f, ferr
}

// firstLine passes output on and keeps the first line that starts with
// prefix, so an error can say what went wrong instead of an exit status.
type firstLine struct {
	w      io.Writer
	prefix string
	buf    []byte
	line   string
}

// Write looks only at complete lines: output can arrive in pieces that end
// in the middle of one.
func (l *firstLine) Write(p []byte) (int, error) {
	if l.line == "" && len(l.buf) < 4096 {
		l.buf = append(l.buf, p...)
		if i := strings.LastIndexByte(string(l.buf), '\n'); i >= 0 {
			l.find(string(l.buf[:i]))
		}
	}
	return l.w.Write(p)
}

func (l *firstLine) find(text string) {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, l.prefix) && !strings.Contains(line, "Exiting with failure status") {
			l.line = strings.TrimSpace(line)
			return
		}
	}
}

func (l *firstLine) wrap(err error) error {
	if l.line == "" {
		l.find(string(l.buf)) // output that didn't end with a newline
	}
	if l.line != "" {
		return fmt.Errorf("%s (%w)", l.line, err)
	}
	if strings.HasSuffix(l.prefix, ": ") {
		return fmt.Errorf("%s%w", l.prefix, err)
	}
	return err
}

func dumpDatabase(ctx context.Context, out io.Writer, name, path string) (protocol.BackupFile, error) {
	w, err := createHashed(path)
	if err != nil {
		return protocol.BackupFile{}, err
	}
	gz := gzip.NewWriter(w)
	cmd := databaseDumpCommand(ctx, name)
	stderr := &firstLine{w: out, prefix: "mysqldump: "}
	cmd.Stdout, cmd.Stderr = gz, stderr
	cmd.WaitDelay = 10 * time.Second
	err = cmd.Run()
	if err != nil {
		err = stderr.wrap(err)
	} else if cerr := gz.Close(); cerr != nil {
		err = cerr
	}
	f, ferr := w.finish()
	if err != nil {
		return f, err
	}
	return f, ferr
}

// deleteBackup removes one backup folder, then the folders above it that it
// leaves empty. The location was checked by ParseBackupLocation.
func deleteBackup(out io.Writer, location string) error {
	root := rooted(backupRoot)
	dir := filepath.Join(root, filepath.FromSlash(location))
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(out, "already gone")
		return nil
	} else if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a backup folder", location)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	for parent := filepath.Dir(dir); parent != root && strings.HasPrefix(parent, root+"/"); parent = filepath.Dir(parent) {
		if os.Remove(parent) != nil { // not empty
			break
		}
	}
	return nil
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
