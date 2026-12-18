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
	"time"

	"github.com/arman-arif/control-portal/protocol"
)

// The site user unpacks a backup into a new folder next to the site, and only
// then swaps it in, so a failed restore leaves the site as it was. Both run as
// the site user: a crafted archive can't write outside the site's home.
const (
	unpackScript = `set -e
rm -rf -- "$1"
mkdir -m 750 -- "$1"
exec tar --extract --gzip --file=- --directory="$1" --preserve-permissions --no-same-owner`

	// $1 site folder, $2 unpacked backup, $3 where the old folder goes, $4
	// non-empty to keep the current .env.
	swapScript = `set -e
if [ -n "$4" ]; then
	if [ -e "$1/.env" ] || [ -L "$1/.env" ]; then cp -P -p -- "$1/.env" "$2/.env"; else rm -f -- "$2/.env"; fi
fi
rm -rf -- "$3"
if [ -e "$1" ] || [ -L "$1" ]; then mv -- "$1" "$3"; fi
if ! mv -- "$2" "$1"; then
	if [ -e "$3" ]; then mv -- "$3" "$1"; fi
	exit 1
fi
rm -rf -- "$3"`
)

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
	dir := filepath.Join(rooted(backupRoot), filepath.FromSlash(r.Location))
	files := map[string]protocol.BackupFile{}
	steps := []step{{title: "read the backup's manifest", fn: func(context.Context, io.Writer) error {
		m, err := readManifest(dir)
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
		steps = append(steps, step{title: "check the database dumps", fn: func(_ context.Context, out io.Writer) error {
			for _, d := range r.Databases {
				f := files[protocol.BackupDumpName(d.Name)]
				if err := checkFile(filepath.Join(dir, f.Name), f); err != nil {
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
				return unpackSite(ctx, out, s, filepath.Join(dir, protocol.BackupFilesArchive), files[protocol.BackupFilesArchive], unpacked)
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
				return ensureRestoredSiteDirs(out, s)
			}})
	}
	for _, d := range r.Databases {
		steps = append(steps, step{title: "restore the database " + d.Into + " from " + protocol.BackupDumpName(d.Name), fn: func(ctx context.Context, out io.Writer) error {
			f := files[protocol.BackupDumpName(d.Name)]
			return loadDatabase(ctx, out, d.Into, filepath.Join(dir, f.Name), f)
		}})
	}
	return steps
}

func readManifest(dir string) (protocol.BackupManifest, error) {
	var m protocol.BackupManifest
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return m, errors.New("the backup is missing or incomplete: it has no manifest")
	} else if err != nil {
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

func openChecked(path string, want protocol.BackupFile) (*checkedReader, *os.File, error) {
	f, err := os.Open(path)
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
func checkFile(path string, want protocol.BackupFile) error {
	c, f, err := openChecked(path, want)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(io.Discard, c); err != nil {
		return err
	}
	return c.verify()
}

func unpackSite(ctx context.Context, out io.Writer, s protocol.Site, archive string, want protocol.BackupFile, unpacked string) error {
	c, f, err := openChecked(archive, want)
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
		if rm, err := siteScriptCommand(context.Background(), s, `rm -rf -- "$1"`, rooted(unpacked)); err == nil {
			rm.Run()
		}
		if copyErr != nil {
			return copyErr
		}
		return stderr.wrap(runErr)
	}
	return nil
}

// loadDatabase drops a database, creates it again and loads a dump into it.
// The dump's checksum was checked before, so a damaged file never costs data.
func loadDatabase(ctx context.Context, out io.Writer, name, dump string, want protocol.BackupFile) error {
	c, f, err := openChecked(dump, want)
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
