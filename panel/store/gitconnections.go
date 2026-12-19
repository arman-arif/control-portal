package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// GitConnection is an account's OAuth application with gitlab.com or
// Bitbucket and, once approved, its tokens. The secrets are sealed.
type GitConnection struct {
	UserID       int64
	Provider     string
	ClientID     string
	ClientSecret []byte
	AccessToken  []byte
	RefreshToken []byte
	ExpiresAt    *time.Time
	Username     string
}

// Connected reports whether the account approved the connection.
func (c GitConnection) Connected() bool { return c.AccessToken != nil }

const gitConnectionCols = `user_id, provider, client_id, client_secret, access_token, refresh_token, expires_at, username`

func scanGitConnection(row pgx.Row) (GitConnection, error) {
	var c GitConnection
	err := row.Scan(&c.UserID, &c.Provider, &c.ClientID, &c.ClientSecret, &c.AccessToken, &c.RefreshToken, &c.ExpiresAt, &c.Username)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *Store) GetGitConnection(ctx context.Context, userID int64, provider string) (GitConnection, error) {
	return scanGitConnection(s.db.QueryRow(ctx, `SELECT `+gitConnectionCols+` FROM git_connections WHERE user_id=$1 AND provider=$2`, userID, provider))
}

func (s *Store) ListGitConnections(ctx context.Context, userID int64) ([]GitConnection, error) {
	rows, err := s.db.Query(ctx, `SELECT `+gitConnectionCols+` FROM git_connections WHERE user_id=$1 ORDER BY provider`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GitConnection{}
	for rows.Next() {
		c, err := scanGitConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// SaveGitApp stores the OAuth application. A changed application starts
// unconnected: its old tokens belong to the old one.
func (s *Store) SaveGitApp(ctx context.Context, userID int64, provider, clientID string, sealedSecret []byte) error {
	_, err := s.db.Exec(ctx, `INSERT INTO git_connections(user_id, provider, client_id, client_secret) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, provider) DO UPDATE SET client_id=$3, client_secret=$4, access_token=NULL, refresh_token=NULL,
			expires_at=NULL, username='', state_hash='', state_expires=NULL`, userID, provider, clientID, sealedSecret)
	return err
}

func (s *Store) DeleteGitConnection(ctx context.Context, userID int64, provider string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM git_connections WHERE user_id=$1 AND provider=$2`, userID, provider)
	return err
}

// StartGitApproval remembers the state of an approval the browser is sent
// off to, for ten minutes.
func (s *Store) StartGitApproval(ctx context.Context, userID int64, provider, stateHash string) error {
	tag, err := s.db.Exec(ctx, `UPDATE git_connections SET state_hash=$3, state_expires=now() + interval '10 minutes'
		WHERE user_id=$1 AND provider=$2`, userID, provider, stateHash)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// FinishGitApproval uses up the state: it reports true once, for the state
// that was started and has not run out.
func (s *Store) FinishGitApproval(ctx context.Context, userID int64, provider, stateHash string) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE git_connections SET state_hash='', state_expires=NULL
		WHERE user_id=$1 AND provider=$2 AND state_hash=$3 AND state_hash<>'' AND state_expires > now()`, userID, provider, stateHash)
	return err == nil && tag.RowsAffected() == 1, err
}

// SetGitTokens stores new tokens; username is kept when empty.
func (s *Store) SetGitTokens(ctx context.Context, userID int64, provider string, access, refresh []byte, expiresAt time.Time, username string) error {
	_, err := s.db.Exec(ctx, `UPDATE git_connections SET access_token=$3, refresh_token=$4, expires_at=$5,
		username=CASE WHEN $6='' THEN username ELSE $6 END WHERE user_id=$1 AND provider=$2`, userID, provider, access, refresh, expiresAt, username)
	return err
}

// ClearGitTokens disconnects, keeping the application.
func (s *Store) ClearGitTokens(ctx context.Context, userID int64, provider string) error {
	_, err := s.db.Exec(ctx, `UPDATE git_connections SET access_token=NULL, refresh_token=NULL, expires_at=NULL, username=''
		WHERE user_id=$1 AND provider=$2`, userID, provider)
	return err
}
