package protocol

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Backup actions. A backup is a folder of files under the agent's backup
// root, named by Location; the panel records each one and only ever asks the
// agent to delete a location it recorded.
const (
	ActionBackupCreate = "backup.create" // params: Backup
	ActionBackupDelete = "backup.delete" // params: Backup{Location}
	// ActionBackupRestore puts a backup's files and databases back. It
	// replaces the site folder and drops and reloads each database.
	ActionBackupRestore = "backup.restore" // params: BackupRestore
)

// Backup kinds: a site's folder with the databases chosen for it, or one
// database on its own.
const (
	BackupKindSite     = "site"
	BackupKindDatabase = "database"
)

// BackupFormat is the version of the backup layout written in manifests.
const BackupFormat = 1

// Backup describes a backup to make. Exactly one of Site and the single
// database of a database backup is the subject; a site backup may also dump
// databases.
type Backup struct {
	// Location is the backup's path below the backup root, made by
	// BackupLocation.
	Location  string   `json:"location"`
	Site      *Site    `json:"site,omitempty"`
	Databases []string `json:"databases,omitempty"`
	// Storage, when set, holds the backup instead of the server's disk.
	Storage *S3Storage `json:"storage,omitempty"`
}

// BackupManifest is written last into every finished backup and returned to
// the panel. A backup without one is incomplete.
type BackupManifest struct {
	Format    int          `json:"format"`
	Kind      string       `json:"kind"`
	Site      string       `json:"site,omitempty"` // domain
	Databases []string     `json:"databases"`
	Files     []BackupFile `json:"files"`
	Created   time.Time    `json:"created"`
	Agent     string       `json:"agent"`
}

type BackupFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Size is the total size of the backup's files.
func (m BackupManifest) Size() int64 {
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

// Names of the files in a backup.
const BackupFilesArchive = "files.tar.gz"

func BackupDumpName(db string) string { return "db-" + db + ".sql.gz" }

const maxBackupDatabases = 50

var backupStampPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$`)

// BackupLocation names a new backup: <server>/<sites|databases>/<name>/<stamp>-<suffix>.
// suffix is 8 lower-case hex digits that keep two backups in the same second apart.
func BackupLocation(serverID int64, kind, name string, at time.Time, suffix string) string {
	dir := "sites"
	if kind == BackupKindDatabase {
		dir = "databases"
	}
	return fmt.Sprintf("%d/%s/%s/%s-%s", serverID, dir, name, at.UTC().Format("20060102T150405Z"), suffix)
}

// ParseBackupLocation checks a location strictly, since the agent joins it to
// its backup root and deletes what it names, and returns its kind and name.
func ParseBackupLocation(loc string) (kind, name string, err error) {
	parts := strings.Split(loc, "/")
	if len(parts) != 4 {
		return "", "", errors.New("malformed backup location")
	}
	if id, err := strconv.ParseInt(parts[0], 10, 64); err != nil || id <= 0 || strconv.FormatInt(id, 10) != parts[0] {
		return "", "", errors.New("malformed backup location")
	}
	if !backupStampPattern.MatchString(parts[3]) {
		return "", "", errors.New("malformed backup location")
	}
	switch parts[1] {
	case "sites":
		if err := ValidateDomain(parts[2]); err != nil {
			return "", "", err
		}
		return BackupKindSite, parts[2], nil
	case "databases":
		if err := ValidateDBName(parts[2]); err != nil {
			return "", "", err
		}
		return BackupKindDatabase, parts[2], nil
	}
	return "", "", errors.New("malformed backup location")
}

// Validate checks a backup to make.
func (b Backup) Validate() error {
	kind, name, err := ParseBackupLocation(b.Location)
	if err != nil {
		return err
	}
	if b.Storage != nil {
		if err := b.Storage.Validate(false); err != nil {
			return err
		}
	}
	if len(b.Databases) > maxBackupDatabases {
		return fmt.Errorf("at most %d databases in one backup", maxBackupDatabases)
	}
	for i, d := range b.Databases {
		if err := ValidateDBName(d); err != nil {
			return err
		}
		if slices.Contains(b.Databases[:i], d) {
			return fmt.Errorf("database %q is listed twice", d)
		}
	}
	switch kind {
	case BackupKindSite:
		if b.Site == nil {
			return errors.New("a site backup needs its site")
		}
		if err := b.Site.Validate(); err != nil {
			return err
		}
		if b.Site.Domain != name {
			return errors.New("the backup location doesn't match the site")
		}
	case BackupKindDatabase:
		if b.Site != nil || len(b.Databases) != 1 || b.Databases[0] != name {
			return errors.New("a database backup holds exactly its own database")
		}
	}
	return nil
}

// BackupRestore says what to restore from a backup, and where to.
type BackupRestore struct {
	Location string     `json:"location"`
	Storage  *S3Storage `json:"storage,omitempty"`
	// Site, when set, gets the backup's files: its folder is replaced.
	Site *Site `json:"site,omitempty"`
	// KeepEnv keeps the site's current .env instead of the backup's.
	KeepEnv bool `json:"keep_env,omitempty"`
	// Databases are loaded from the backup's dumps, each into a database
	// that is dropped and created again first.
	Databases []BackupDBTarget `json:"databases,omitempty"`
	// Env, for a staging copy, points the restored .env at other databases.
	Env *EnvDBRewrite `json:"env,omitempty"`
	// RequiresBackups are backups the panel made just before, for this
	// restore; it refuses to send the job unless they all succeeded.
	RequiresBackups []int64 `json:"requires_backups,omitempty"`
}

// EnvDBRewrite changes the database lines of a restored .env, and only them:
// DB_DATABASE when it names one of Renames, and DB_USERNAME and DB_PASSWORD.
type EnvDBRewrite struct {
	Renames map[string]string `json:"renames"`
	User    string            `json:"user"`
	// UserID is the panel's database user, whose password it adds as
	// Password when it sends the job; the password is never kept with it.
	UserID   int64  `json:"user_id"`
	Password string `json:"password,omitempty"`
}

func (e EnvDBRewrite) Validate(needPassword bool) error {
	for from, to := range e.Renames {
		if err := ValidateDBName(from); err != nil {
			return err
		}
		if err := ValidateDBName(to); err != nil {
			return err
		}
	}
	if err := ValidateDBName(e.User); err != nil {
		return err
	}
	if needPassword {
		return ValidateDBPassword(e.Password)
	}
	return nil
}

// BackupDBTarget loads the dump of database Name into database Into.
type BackupDBTarget struct {
	Name string `json:"name"`
	Into string `json:"into"`
}

func (r BackupRestore) Validate() error {
	kind, name, err := ParseBackupLocation(r.Location)
	if err != nil {
		return err
	}
	if r.Storage != nil {
		if err := r.Storage.Validate(false); err != nil {
			return err
		}
	}
	if r.Site == nil && len(r.Databases) == 0 {
		return errors.New("choose something to restore")
	}
	if r.Env != nil {
		if r.Site == nil {
			return errors.New("only a restore of files has a .env to change")
		}
		if err := r.Env.Validate(false); err != nil {
			return err
		}
	}
	if r.Site != nil {
		if kind != BackupKindSite {
			return errors.New("a database backup has no files to restore")
		}
		if err := r.Site.Validate(); err != nil {
			return err
		}
	}
	if len(r.Databases) > maxBackupDatabases {
		return fmt.Errorf("at most %d databases in one restore", maxBackupDatabases)
	}
	for i, d := range r.Databases {
		if err := ValidateDBName(d.Name); err != nil {
			return err
		}
		if err := ValidateDBName(d.Into); err != nil {
			return err
		}
		for _, e := range r.Databases[:i] {
			if e.Into == d.Into || e.Name == d.Name {
				return fmt.Errorf("database %q is listed twice", d.Into)
			}
		}
		if kind == BackupKindDatabase && d.Name != name {
			return errors.New("a database backup holds only its own database")
		}
	}
	return nil
}
