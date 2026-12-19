package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrPasskeyAdded means the credential is saved already.
var ErrPasskeyAdded = errors.New("passkey already added")

// Passkey is a WebAuthn credential that finishes a login. Credential is the
// library's JSON; the API never sends it.
type Passkey struct {
	ID         int64           `json:"id"`
	Name       string          `json:"name"`
	Credential json.RawMessage `json:"-"`
	CreatedAt  time.Time       `json:"created_at"`
	LastUsedAt *time.Time      `json:"last_used_at"`
}

func (s *Store) Passkeys(ctx context.Context, userID int64) ([]Passkey, error) {
	rows, err := s.db.Query(ctx, `SELECT id, name, credential, created_at, last_used_at FROM passkeys WHERE user_id=$1 ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Passkey, error) {
		var p Passkey
		err := row.Scan(&p.ID, &p.Name, &p.Credential, &p.CreatedAt, &p.LastUsedAt)
		return p, err
	})
}

// WebAuthnID returns the user's WebAuthn handle, made from fresh if they
// have none yet.
func (s *Store) WebAuthnID(ctx context.Context, userID int64, fresh []byte) ([]byte, error) {
	var id []byte
	err := s.db.QueryRow(ctx, `UPDATE users SET webauthn_id = COALESCE(webauthn_id, $2) WHERE id=$1 RETURNING webauthn_id`, userID, fresh).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return id, err
}

// SetUserWebAuthnSession keeps the ceremony of a passkey being added.
func (s *Store) SetUserWebAuthnSession(ctx context.Context, userID int64, session []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET webauthn_session=$2 WHERE id=$1`, userID, session)
	return err
}

// TakeUserWebAuthnSession returns the ceremony of a passkey being added and
// forgets it, so it can be finished once.
func (s *Store) TakeUserWebAuthnSession(ctx context.Context, userID int64) ([]byte, error) {
	var session []byte
	err := s.db.QueryRow(ctx, `UPDATE users u SET webauthn_session=NULL FROM users prev
		WHERE u.id=$1 AND prev.id=u.id AND prev.webauthn_session IS NOT NULL RETURNING prev.webauthn_session`, userID).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return session, err
}

// AddPasskey saves a passkey. It reports whether recovery codes were made,
// that is whether it is the user's first method.
func (s *Store) AddPasskey(ctx context.Context, userID int64, name string, credentialID []byte, credential []byte, recoveryHashes [][]byte) (bool, error) {
	var made bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		made, err = turnOn(ctx, tx, userID, recoveryHashes,
			`INSERT INTO passkeys(user_id, name, credential_id, credential) VALUES ($1, $2, $3, $4)`, name, credentialID, credential)
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return false, ErrPasskeyAdded
	}
	return made, err
}

// RenamePasskey changes the name a user gave a passkey.
func (s *Store) RenamePasskey(ctx context.Context, userID, id int64, name string) error {
	tag, err := s.db.Exec(ctx, `UPDATE passkeys SET name=$3 WHERE user_id=$1 AND id=$2`, userID, id, name)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeletePasskey removes a passkey, and the recovery codes if it was the
// user's last method.
func (s *Store) DeletePasskey(ctx context.Context, userID, id int64) error {
	return s.turnOff(ctx, userID, `DELETE FROM passkeys WHERE user_id=$1 AND id=$2`, id)
}

// PasskeyUsed saves a passkey's credential after a login (its sign count).
func (s *Store) PasskeyUsed(ctx context.Context, userID int64, credentialID []byte, credential []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE passkeys SET credential=$3, last_used_at=now() WHERE user_id=$1 AND credential_id=$2`,
		userID, credentialID, credential)
	return err
}

// SetPendingWebAuthnSession keeps the ceremony of a passkey login.
func (s *Store) SetPendingWebAuthnSession(ctx context.Context, tokenHash, session []byte) error {
	tag, err := s.db.Exec(ctx, `UPDATE sessions SET webauthn_session=$2 WHERE token_hash=$1 AND pending AND expires_at > now()`, tokenHash, session)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
