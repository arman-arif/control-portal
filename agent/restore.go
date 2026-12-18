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
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// The site user unpacks a backup into a new folder next to the site, and only
// then swaps it in, so a failed restore leaves the site as it was. Both run as
// the site user: a crafted archive can't write outside the site's home.
// Leftovers of an earlier attempt, and the old folder after a swap, are
// removed by the agent as root: the site user may be unable to empty a folder
// that root once wrote into. os.RemoveAll never follows symlinks.
const (
	unpackScript = `set -e
mkdir -m 750 -- "$1"
exec tar --extract --gzip --file=- --directory="$1" --preserve-permissions --no-same-owner`

	// $1 site folder, $2 unpacked backup, $3 where the old folder goes, $4
	// non-empty to keep the current .env.
	swapScript = `set -e
if [ -n "$4" ]; then
	if [ -e "$1/.env" ] || [ -L "$1/.env" ]; then cp -P -p -- "$1/.env" "$2/.env"; else rm -f -- "$2/.env"; fi
fi
if [ -e "$1" ] || [ -L "$1" ]; then mv -- "$1" "$3"; fi
if ! mv -- "$2" "$1"; then
	if [ -e "$3" ]; then mv -- "$3" "$1"; fi
	exit 1
fi`
)

// envRewriteScript points a restored .env at other databases. $1 is the site
// folder, $2 the renames as "from=to" words; the user and password come in
// the environment, never on the command line, where other users could see
// them. Only DB_DATABASE (when it names a renamed database), DB_USERNAME and
// DB_PASSWORD lines change.
const envRewriteScript = `set -e
f="$1/.env"
[ -f "$f" ] || { echo "no .env to change"; exit 0; }
tmp=$(mktemp "$1/.env.keel-XXXXXX")
trap 'rm -f "$tmp"' EXIT
awk -v renames="$2" '
BEGIN { n = split(renames, r, " "); for (i = 1; i <= n; i++) { split(r[i], kv, "="); map[kv[1]] = kv[2] } }
/^DB_DATABASE=/ {
	v = substr($0, 13); q = substr(v, 1, 1)
	if (q == "\"" || q == "\047") { v = substr(v, 2, length(v) - 2) }
	if (v in map) { print "DB_DATABASE=" map[v]; next }
}
/^DB_USERNAME=/ { print "DB_USERNAME=" ENVIRON["KEEL_DB_USER"]; next }
/^DB_PASSWORD=/ { print "DB_PASSWORD=" ENVIRON["KEEL_DB_PASSWORD"]; next }
{ print }' "$f" > "$tmp"
chmod 640 "$tmp"
mv -f "$tmp" "$f"
trap - EXIT
echo "pointed .env at the staging databases"`

// Commands a restore runs, replaceable in tests.
var (
	siteScriptCommand = func(ctx context.Context, s protocol.Site, script string, args ...string) (*exec.Cmd, error) {
		cmd, err := siteUserCommand(ctx, s, "sh", append([]string{"-c", script, "sh"}, args...)...)
		if err != nil {
			return nil, err
		}
		cmd.Dir = rooted(s.HomeDir())
		cmd.Env = userEnv(s)
		return cmd, nil
	}
	// databaseLoadCommand reads SQL from stdin into a database, as database
	// root over the socket.
	databaseLoadCommand = func(ctx context.Context, name string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "mysql", "--protocol=socket", "--user=root", "--default-character-set=utf8mb4", name)
		cmd.Env = commandEnv()
		return cmd
	}
	ensureRestoredSiteDirs = ensureSiteDirs
)

func runRestoreJob(ctx context.Context, send sendFunc, id string, raw json.RawMessage) protocol.JobResult {
	var r protocol.BackupRestore
	if err := json.Unmarshal(raw, &r); err != nil {
		return protocol.JobResult{Error: "malformed params"}
	}
	if err := r.Validate(); err != nil {
		return protocol.JobResult{Error: err.Error()}
	}
	if r.Env != nil {
		if err := r.Env.Validate(true); err != nil {
			return protocol.JobResult{Error: err.Error()}
		}
	}
	if len(r.Databases) > 0 {
		inv, err := collectInventory(ctx)
		if err != nil {
			return protocol.JobResult{Error: "checking installed packages: " + err.Error()}
		}
		if inv.MySQL == "" && inv.MariaDB == "" {
			return protocol.JobResult{Error: "neither MySQL nor MariaDB is installed, so the databases can't be restored"}
		}
	}
	return runSteps(ctx, send, id, restoreSteps(r))
}

// restoreSteps checks the whole backup before it changes anything: the
// manifest, and the checksum of every dump. The archive's checksum is checked
// while it is unpacked, before the swap.
func restoreSteps(r protocol.BackupRestore) []step {
	store, err := openBackupFiles(r.Storage, r.Location)
	if err != nil {
		return []step{{title: "open the backup", fn: func(context.Context, io.Writer) error { return err }}}
	}
	files := map[string]protocol.BackupFile{}
	steps := []step{{title: "read the backup's manifest", fn: func(ctx context.Context, _ io.Writer) error {
		m, err := readManifest(ctx, store)
		if err != nil {
			return err
		}
		for _, f := range m.Files {
			files[f.Name] = f
		}
		if r.Site != nil {
			if _, ok := files[protocol.BackupFilesArchive]; !ok {
				return errors.New("the backup holds no files")
			}
		}
		for _, d := range r.Databases {
			if _, ok := files[protocol.BackupDumpName(d.Name)]; !ok {
				return fmt.Errorf("the backup holds no dump of %s", d.Name)
			}
		}
		return nil
	}}}
	if len(r.Databases) > 0 {
		steps = append(steps, step{title: "check the database dumps", fn: func(ctx context.Context, out io.Writer) error {
			for _, d := range r.Databases {
				f := files[protocol.BackupDumpName(d.Name)]
				if err := checkFile(ctx, store, f); err != nil {
					return err
				}
				fmt.Fprintf(out, "%s: %s, checksum matches\n", f.Name, formatBytes(f.Size))
			}
			return nil
		}})
	}
	if r.Site != nil {
		s := *r.Site
		unpacked := s.Dir() + ".keel-restore"
		steps = append(steps,
			step{title: "unpack the files into " + unpacked, fn: func(ctx context.Context, out io.Writer) error {
				for _, leftover := range []string{unpacked, s.Dir() + ".keel-old"} {
					if err := os.RemoveAll(rooted(leftover)); err != nil {
						return fmt.Errorf("removing what an earlier restore left: %w", err)
					}
				}
				return unpackSite(ctx, out, s, store, files[protocol.BackupFilesArchive], unpacked)
			}},
			step{title: "put the restored files in place of " + s.Dir(), fn: func(ctx context.Context, out io.Writer) error {
				keep := ""
				if r.KeepEnv {
					keep = "1"
					fmt.Fprintln(out, "keeping the current .env")
				}
				cmd, err := siteScriptCommand(ctx, s, swapScript, rooted(s.Dir()), rooted(unpacked), rooted(s.Dir()+".keel-old"), keep)
				if err != nil {
					return err
				}
				cmd.Stdout, cmd.Stderr = out, out
				if err := cmd.Run(); err != nil {
					return fmt.Errorf("swapping the folders: %w", err)
				}
				// The restore is done; a folder that won't go away is only
				// worth a note.
				if err := os.RemoveAll(rooted(s.Dir() + ".keel-old")); err != nil {
					fmt.Fprintf(out, "note: couldn't remove the old files in %s.keel-old: %v\n", s.Dir(), err)
				}
				return ensureRestoredSiteDirs(out, s)
			}})
		if r.Env != nil {
			env := *r.Env
			steps = append(steps, step{title: "change the database settings in .env", fn: func(ctx context.Context, out io.Writer) error {
				return rewriteEnv(ctx, out, s, env)
			}})
		}
	}
	for _, d := range r.Databases {
		steps = append(steps, step{title: "restore the database " + d.Into + " from " + protocol.BackupDumpName(d.Name), fn: func(ctx context.Context, out io.Writer) error {
			f := files[protocol.BackupDumpName(d.Name)]
			return loadDatabase(ctx, out, d.Into, store, f)
		}})
	}
	return steps
}

func rewriteEnv(ctx context.Context, out io.Writer, s protocol.Site, e protocol.EnvDBRewrite) error {
	renames := make([]string, 0, len(e.Renames))
	for from, to := range e.Renames {
		renames = append(renames, from+"="+to)
	}
	sort.Strings(renames)
	cmd, err := siteScriptCommand(ctx, s, envRewriteScript, rooted(s.Dir()), strings.Join(renames, " "))
	if err != nil {
		return err
	}
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "KEEL_DB_USER="+e.User, "KEEL_DB_PASSWORD="+e.Password)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("changing .env: %w", err)
	}
	return nil
}

func readManifest(ctx context.Context, store backupFiles) (protocol.BackupManifest, error) {
	var m protocol.BackupManifest
	r, err := store.open(ctx, "manifest.json")
	if errors.Is(err, os.ErrNotExist) {
		return m, errors.New("the backup is missing or incomplete: it has no manifest")
	} else if err != nil {
		return m, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("the backup's manifest is unreadable: %w", err)
	}
	if m.Format != protocol.BackupFormat {
		return m, fmt.Errorf("the backup has format %d, which this agent can't read", m.Format)
	}
	return m, nil
}

// checkedReader passes a backup file through and fails at the end if its
// size or SHA-256 differ from the manifest's.
type checkedReader struct {
	r    io.Reader
	h    hash.Hash
	n    int64
	want protocol.BackupFile
}

func openChecked(ctx context.Context, store backupFiles, want protocol.BackupFile) (*checkedReader, io.Closer, error) {
	f, err := store.open(ctx, want.Name)
	if err != nil {
		return nil, nil, err
	}
	return &checkedReader{r: f, h: sha256.New(), want: want}, f, nil
}

func (c *checkedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.h.Write(p[:n])
	c.n += int64(n)
	if err == io.EOF {
		if verr := c.verify(); verr != nil {
			return n, verr
		}
	}
	return n, err
}

func (c *checkedReader) verify() error {
	if c.n != c.want.Size || hex.EncodeToString(c.h.Sum(nil)) != c.want.SHA256 {
		return fmt.Errorf("%s doesn't match the manifest: the backup is damaged", c.want.Name)
	}
	return nil
}

// checkFile reads a whole file and checks it against the manifest.
func checkFile(ctx context.Context, store backupFiles, want protocol.BackupFile) error {
	c, f, err := openChecked(ctx, store, want)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(io.Discard, c); err != nil {
		return err
	}
	return c.verify()
}

func unpackSite(ctx context.Context, out io.Writer, s protocol.Site, store backupFiles, want protocol.BackupFile, unpacked string) error {
	c, f, err := openChecked(ctx, store, want)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd, err := siteScriptCommand(ctx, s, unpackScript, rooted(unpacked))
	if err != nil {
		return err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stderr := &firstLine{w: out, prefix: "tar: "}
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	_, copyErr := io.Copy(stdin, c)
	stdin.Close()
	runErr := cmd.Wait()
	if copyErr == nil {
		// tar may stop reading before the end; the checksum covers it all.
		_, copyErr = io.Copy(io.Discard, c)
		if copyErr == nil {
			copyErr = c.verify()
		}
	}
	if copyErr != nil || runErr != nil {
		// Leave nothing half-unpacked behind.
		os.RemoveAll(rooted(unpacked))
		if copyErr != nil {
			return copyErr
		}
		return stderr.wrap(runErr)
	}
	return nil
}

// loadDatabase replaces a database with a dump. The dump's checksum was
// checked before, so a damaged file never costs data; and the database is
// dumped first, so that if loading fails it is put back as it was.
func loadDatabase(ctx context.Context, out io.Writer, name string, store backupFiles, want protocol.BackupFile) error {
	safety, err := saveDatabase(ctx, out, name)
	if err != nil {
		return err
	}
	path := filepath.Join(safety.store.dir, safety.file.Name)
	loadErr := replaceDatabase(ctx, out, name, store, want)
	if loadErr == nil {
		os.Remove(path)
		return nil
	}
	fmt.Fprintf(out, "loading failed; putting %s back as it was\n", name)
	if err := replaceDatabase(ctx, out, name, safety.store, safety.file); err != nil {
		return fmt.Errorf("%w; putting the database back also failed (%v), its earlier contents are in %s", loadErr, err, strings.TrimPrefix(path, sysRoot))
	}
	os.Remove(path)
	return fmt.Errorf("%w; %s was put back as it was", loadErr, name)
}

type savedDatabase struct {
	store localFiles
	file  protocol.BackupFile
}

// saveDatabase dumps a database as it is now into the backup root, if there
// is room for it.
func saveDatabase(ctx context.Context, out io.Writer, name string) (savedDatabase, error) {
	need, err := databaseSizes(ctx, []string{name})
	if err != nil {
		return savedDatabase{}, fmt.Errorf("measuring %s: %w", name, err)
	}
	dir := filepath.Join(rooted(backupRoot), ".before-restore")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return savedDatabase{}, err
	}
	free, err := freeSpace(dir)
	if err != nil {
		return savedDatabase{}, err
	}
	if free < need+backupHeadroom {
		return savedDatabase{}, fmt.Errorf("not enough free disk space to keep a copy of %s while it is restored: it takes up to %s and %s is free", name, formatBytes(need), formatBytes(free))
	}
	store := localFiles{dir: dir, shown: backupRoot + "/.before-restore"}
	fileName := fmt.Sprintf("%s-%d.sql.gz", name, time.Now().UnixNano())
	f, err := dumpDatabase(ctx, out, name, store, fileName)
	if err != nil {
		os.Remove(filepath.Join(dir, fileName))
		os.Remove(filepath.Join(dir, fileName+".part"))
		return savedDatabase{}, fmt.Errorf("keeping a copy of %s before the restore: %w", name, err)
	}
	fmt.Fprintf(out, "kept a copy of %s as it is now (%s) in case loading fails\n", name, formatBytes(f.Size))
	return savedDatabase{store: store, file: f}, nil
}

// replaceDatabase drops a database, creates it again and loads a gzipped
// dump into it.
func replaceDatabase(ctx context.Context, out io.Writer, name string, store backupFiles, want protocol.BackupFile) error {
	c, f, err := openChecked(ctx, store, want)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(c)
	if err != nil {
		return fmt.Errorf("%s: %w", want.Name, err)
	}
	// The name passed protocol.ValidateDBName.
	if _, err := runMySQL(ctx, out, "DROP DATABASE IF EXISTS `"+name+"`;\nCREATE DATABASE `"+name+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n"); err != nil {
		return err
	}
	cmd := databaseLoadCommand(ctx, name)
	stderr := &firstLine{w: out, prefix: "ERROR"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = zr, out, stderr
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("loading %s: %w", name, stderr.wrap(err))
	}
	return nil
}
