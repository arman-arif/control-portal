package protocol

import (
	"testing"
	"time"
)

func TestBackupLocation(t *testing.T) {
	at := time.Date(2026, 12, 18, 9, 5, 7, 0, time.FixedZone("x", 6*3600))
	loc := BackupLocation(7, BackupKindSite, "example.com", at, "0a1b2c3d")
	if loc != "7/sites/example.com/20261218T030507Z-0a1b2c3d" {
		t.Fatalf("location = %q", loc)
	}
	if kind, name, err := ParseBackupLocation(loc); err != nil || kind != BackupKindSite || name != "example.com" {
		t.Fatalf("parse = %q %q %v", kind, name, err)
	}
	db := BackupLocation(7, BackupKindDatabase, "shop_main", at, "0a1b2c3d")
	if kind, name, err := ParseBackupLocation(db); err != nil || kind != BackupKindDatabase || name != "shop_main" {
		t.Fatalf("parse %q = %q %q %v", db, kind, name, err)
	}
	// The agent joins a location to its backup root and deletes it, so
	// anything but the exact shape is refused.
	for _, bad := range []string{
		"", "7", "7/sites/example.com", "/7/sites/example.com/20261218T030507Z-0a1b2c3d",
		"7/sites/../20261218T030507Z-0a1b2c3d", "7/sites/example.com/../../etc",
		"07/sites/example.com/20261218T030507Z-0a1b2c3d", "0/sites/example.com/20261218T030507Z-0a1b2c3d",
		"7/other/example.com/20261218T030507Z-0a1b2c3d", "7/databases/mysql/20261218T030507Z-0a1b2c3d",
		"7/sites/example.com/20261218T030507Z-0A1B2C3D", "7/sites/example.com/20261218T030507Z-0a1b2c3d/x",
		"7/databases/Shop/20261218T030507Z-0a1b2c3d", "7/sites/example.com/20261218-0a1b2c3d",
	} {
		if _, _, err := ParseBackupLocation(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestBackupValidate(t *testing.T) {
	site := &Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	at := time.Now()
	siteLoc := BackupLocation(1, BackupKindSite, "example.com", at, "00000000")
	dbLoc := BackupLocation(1, BackupKindDatabase, "shop", at, "00000000")
	good := []Backup{
		{Location: siteLoc, Site: site},
		{Location: siteLoc, Site: site, Databases: []string{"shop", "blog"}},
		{Location: dbLoc, Databases: []string{"shop"}},
	}
	for _, b := range good {
		if err := b.Validate(); err != nil {
			t.Errorf("%+v: %v", b, err)
		}
	}
	other := *site
	other.Domain = "other.com"
	bad := map[string]Backup{
		"site backup without site":  {Location: siteLoc},
		"site doesn't match":        {Location: siteLoc, Site: &other},
		"invalid site":              {Location: siteLoc, Site: &Site{Domain: "example.com"}},
		"bad database":              {Location: siteLoc, Site: site, Databases: []string{"mysql"}},
		"database twice":            {Location: siteLoc, Site: site, Databases: []string{"shop", "shop"}},
		"database backup with site": {Location: dbLoc, Site: site, Databases: []string{"shop"}},
		"database backup, other db": {Location: dbLoc, Databases: []string{"blog"}},
		"database backup, two dbs":  {Location: dbLoc, Databases: []string{"shop", "blog"}},
		"database backup, no db":    {Location: dbLoc},
		"bad location":              {Location: "1/sites/example.com/x", Site: site},
	}
	for name, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestBackupManifestSize(t *testing.T) {
	m := BackupManifest{Files: []BackupFile{{Size: 10}, {Size: 32}}}
	if m.Size() != 42 {
		t.Fatal(m.Size())
	}
}

func TestBackupRestoreValidate(t *testing.T) {
	site := &Site{Domain: "example.com", SystemUser: "k_example_com", WebDir: "public", PHPVersion: "8.3"}
	siteLoc := BackupLocation(1, BackupKindSite, "example.com", time.Now(), "00000000")
	dbLoc := BackupLocation(1, BackupKindDatabase, "shop", time.Now(), "00000000")
	good := []BackupRestore{
		{Location: siteLoc, Site: site},
		{Location: siteLoc, Site: site, KeepEnv: true, Databases: []BackupDBTarget{{"shop", "shop"}, {"blog", "blog"}}},
		{Location: siteLoc, Databases: []BackupDBTarget{{"shop", "shop"}}},
		{Location: dbLoc, Databases: []BackupDBTarget{{"shop", "shop_staging"}}},
	}
	for _, r := range good {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	bad := map[string]BackupRestore{
		"nothing":                 {Location: siteLoc},
		"files from a db backup":  {Location: dbLoc, Site: site},
		"other db from db backup": {Location: dbLoc, Databases: []BackupDBTarget{{"blog", "blog"}}},
		"bad target":              {Location: siteLoc, Databases: []BackupDBTarget{{"shop", "mysql"}}},
		"same target twice":       {Location: siteLoc, Databases: []BackupDBTarget{{"shop", "x"}, {"blog", "x"}}},
		"same source twice":       {Location: siteLoc, Databases: []BackupDBTarget{{"shop", "x"}, {"shop", "y"}}},
		"invalid site":            {Location: siteLoc, Site: &Site{Domain: "example.com"}},
		"bad location":            {Location: "../x", Site: site},
	}
	for name, r := range bad {
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEnvDBRewriteValidate(t *testing.T) {
	site := &Site{Domain: "staging.example.com", SystemUser: "k_staging_example_com", WebDir: "public", PHPVersion: "8.3"}
	loc := BackupLocation(1, BackupKindSite, "example.com", time.Now(), "00000000")
	ok := BackupRestore{Location: loc, Site: site, Env: &EnvDBRewrite{Renames: map[string]string{"shop": "shop_stg"}, User: "stg7", UserID: 3}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := ok.Env.Validate(true); err == nil {
		t.Fatal("accepted no password when one is needed")
	}
	withPassword := *ok.Env
	withPassword.Password = "Abcdefghijklmnop1234"
	if err := withPassword.Validate(true); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]*EnvDBRewrite{
		"bad rename": {Renames: map[string]string{"shop": "Shop;drop"}, User: "stg7"},
		"bad user":   {Renames: map[string]string{}, User: "x y"},
	} {
		r := ok
		r.Env = e
		if err := r.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	noFiles := ok
	noFiles.Site = nil
	noFiles.Databases = []BackupDBTarget{{"shop", "shop_stg"}}
	if err := noFiles.Validate(); err == nil {
		t.Fatal("accepted a .env change without files")
	}
}
