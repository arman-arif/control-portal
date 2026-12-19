// Package store is the panel's PostgreSQL data layer.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

var (
	ErrNotFound   = errors.New("not found")
	ErrEmailTaken = errors.New("email already registered")
)

type Store struct {
	db *pgxpool.Pool
}

func Open(ctx context.Context, url string) (*Store, error) {
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("connecting to database: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() { s.db.Close() }

// Migrate applies any migrations in migrations/ that have not run yet, in
// filename order, each in its own transaction.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	names, err := fs.Glob(migrationFS, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, path := range names {
		name := strings.TrimPrefix(path, "migrations/")
		var exists bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		sql, err := migrationFS.ReadFile(path)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES ($1)`, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %s: %w", name, err)
		}
	}
	return nil
}

// ---- users ----

type User struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	// AccountID is whose servers and sites the user works on: their own
	// (they are its owner) or their team's.
	AccountID int64  `json:"account_id"`
	Role      string `json:"role"`
	// Limited means the user works on chosen servers only (member_servers).
	Limited bool `json:"limited"`
	// Must2FA means the team requires two-factor login and the user has
	// none yet: they can only set it up.
	Must2FA bool `json:"must_2fa"`
}

// RoleOwner is the role of a user on their own account.
const RoleOwner = "owner"

// userCols selects a user (as u) with their account and role.
const userCols = `u.id, u.email, u.created_at,
	COALESCE((SELECT tm.account_id FROM team_members tm WHERE tm.user_id = u.id), u.id),
	COALESCE((SELECT tm.role FROM team_members tm WHERE tm.user_id = u.id), 'owner'),
	COALESCE((SELECT NOT tm.all_servers FROM team_members tm WHERE tm.user_id = u.id), false),
	(SELECT acct.require_2fa FROM users acct
		WHERE acct.id = COALESCE((SELECT tm.account_id FROM team_members tm WHERE tm.user_id = u.id), u.id))
	AND NOT (SELECT ` + hasMethod + ` FROM users WHERE users.id = u.id)`

func (u *User) dest() []any {
	return []any{&u.ID, &u.Email, &u.CreatedAt, &u.AccountID, &u.Role, &u.Limited, &u.Must2FA}
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(ctx context.Context, email, passwordHash string) (User, error) {
	u := User{Email: email}
	err := s.db.QueryRow(ctx,
		`INSERT INTO users(email, password_hash) VALUES ($1, $2) RETURNING id, created_at`,
		email, passwordHash).Scan(&u.ID, &u.CreatedAt)
	u.AccountID, u.Role = u.ID, RoleOwner
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return u, ErrEmailTaken
	}
	return u, err
}

// UserByEmail returns the user and their password hash.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, string, error) {
	var u User
	var hash string
	err := s.db.QueryRow(ctx,
		`SELECT `+userCols+`, u.password_hash FROM users u WHERE u.email=$1`, email).
		Scan(append(u.dest(), &hash)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, "", ErrNotFound
	}
	return u, hash, err
}

// ---- sessions ----

func (s *Store) CreateSession(ctx context.Context, userID int64, tokenHash []byte, expires time.Time) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO sessions(token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash, userID, expires)
	return err
}

func (s *Store) SessionUser(ctx context.Context, tokenHash []byte) (User, error) {
	var u User
	err := s.db.QueryRow(ctx, `SELECT `+userCols+` FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash=$1 AND s.expires_at > now() AND NOT s.pending`, tokenHash).
		Scan(u.dest()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE token_hash=$1`, tokenHash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	return err
}

// ---- servers ----

type Server struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	Hostname     string     `json:"hostname"`
	OS           string     `json:"os"`
	Kernel       string     `json:"kernel"`
	Arch         string     `json:"arch"`
	CPUs         int        `json:"cpus"`
	AgentVersion string     `json:"agent_version"`
	IP           string     `json:"ip"`
	Linked       bool       `json:"linked"`
	LinkedAt     *time.Time `json:"linked_at"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	CreatedAt    time.Time  `json:"created_at"`
	RootTools    bool       `json:"root_tools"`
	// Cloud fields are set for a server Keel created at a provider.
	// CloudAccountID is nil once that account was removed from Keel.
	CloudAccountID *int64 `json:"cloud_account_id"`
	CloudProvider  string `json:"cloud_provider"`
	CloudID        string `json:"cloud_id"`
	CloudRegion    string `json:"cloud_region"`
	CloudSize      string `json:"cloud_size"`
}

const serverCols = `id, name, hostname, os, kernel, arch, cpus, agent_version, ip,
	agent_secret_hash IS NOT NULL, linked_at, last_seen_at, created_at, root_tools,
	cloud_account_id, cloud_provider, cloud_id, cloud_region, cloud_size`

func scanServer(row pgx.Row) (Server, error) {
	var sv Server
	err := row.Scan(&sv.ID, &sv.Name, &sv.Hostname, &sv.OS, &sv.Kernel, &sv.Arch, &sv.CPUs,
		&sv.AgentVersion, &sv.IP, &sv.Linked, &sv.LinkedAt, &sv.LastSeenAt, &sv.CreatedAt, &sv.RootTools,
		&sv.CloudAccountID, &sv.CloudProvider, &sv.CloudID, &sv.CloudRegion, &sv.CloudSize)
	if errors.Is(err, pgx.ErrNoRows) {
		return sv, ErrNotFound
	}
	return sv, err
}

func (s *Store) CreateServer(ctx context.Context, userID int64, name string, tokenHash []byte, tokenExpires time.Time) (Server, error) {
	return scanServer(s.db.QueryRow(ctx, `INSERT INTO servers(user_id, name, install_token_hash, install_token_expires_at)
		VALUES ($1, $2, $3, $4) RETURNING `+serverCols, userID, name, tokenHash, tokenExpires))
}

func (s *Store) ListServers(ctx context.Context, userID int64) ([]Server, error) {
	rows, err := s.db.Query(ctx, `SELECT `+serverCols+` FROM servers WHERE user_id=$1 ORDER BY name, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	servers := []Server{}
	for rows.Next() {
		sv, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		servers = append(servers, sv)
	}
	return servers, rows.Err()
}

func (s *Store) GetServer(ctx context.Context, userID, id int64) (Server, error) {
	return scanServer(s.db.QueryRow(ctx, `SELECT `+serverCols+` FROM servers WHERE id=$1 AND user_id=$2`, id, userID))
}

// DeleteServer removes a server. Its local backups go with it, since they
// were on its disk; backups in a bucket stay, without a server.
func (s *Store) DeleteServer(ctx context.Context, userID, id int64) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM backups WHERE server_id=$1 AND user_id=$2 AND storage='local'`, id, userID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM servers WHERE id=$1 AND user_id=$2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

// ResetInstallToken replaces the install token of a server that has not been
// linked yet.
func (s *Store) ResetInstallToken(ctx context.Context, userID, id int64, tokenHash []byte, expires time.Time) error {
	tag, err := s.db.Exec(ctx, `UPDATE servers SET install_token_hash=$3, install_token_expires_at=$4
		WHERE id=$1 AND user_id=$2 AND agent_secret_hash IS NULL`, id, userID, tokenHash, expires)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// LinkAgent consumes a valid install token and stores the agent's secret.
// The token can only be used once.
func (s *Store) LinkAgent(ctx context.Context, tokenHash, secretHash []byte, hostname, ip string) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `UPDATE servers SET agent_secret_hash=$2, install_token_hash=NULL,
			install_token_expires_at=NULL, hostname=$3, ip=$4, linked_at=now()
		WHERE install_token_hash=$1 AND install_token_expires_at > now() AND agent_secret_hash IS NULL
		RETURNING id`, tokenHash, secretHash, hostname, ip).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

func (s *Store) ServerIDByAgentSecret(ctx context.Context, secretHash []byte) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT id FROM servers WHERE agent_secret_hash=$1`, secretHash).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

type AgentInfo struct {
	Hostname, OS, Kernel, Arch, AgentVersion, IP string
	CPUs                                         int
}

func (s *Store) UpdateAgentInfo(ctx context.Context, id int64, in AgentInfo) error {
	_, err := s.db.Exec(ctx, `UPDATE servers SET hostname=$2, os=$3, kernel=$4, arch=$5, cpus=$6,
		agent_version=$7, ip=$8, last_seen_at=now() WHERE id=$1`,
		id, in.Hostname, in.OS, in.Kernel, in.Arch, in.CPUs, in.AgentVersion, in.IP)
	return err
}

func (s *Store) TouchServer(ctx context.Context, id int64) error {
	_, err := s.db.Exec(ctx, `UPDATE servers SET last_seen_at=now() WHERE id=$1`, id)
	return err
}
