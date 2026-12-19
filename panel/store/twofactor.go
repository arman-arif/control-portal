package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// CreatePendingSession starts a login that has passed the password and
// waits for a second factor.
func (s *Store) CreatePendingSession(ctx context.Context, userID int64, tokenHash []byte, expires time.Time) error {
	_, err := s.db.Exec(ctx, `INSERT INTO sessions(token_hash, user_id, expires_at, pending) VALUES ($1, $2, $3, true)`,
		tokenHash, userID, expires)
	return err
}

// PendingSessionAttempt counts a try at a pending session's second factor
// and returns its user and the number of tries so far, this one included.
func (s *Store) PendingSessionAttempt(ctx context.Context, tokenHash []byte) (User, int, error) {
	var u User
	var attempts int
	err := s.db.QueryRow(ctx, `UPDATE sessions s SET attempts = s.attempts + 1 FROM users u
		WHERE s.token_hash=$1 AND s.pending AND s.expires_at > now() AND u.id = s.user_id
		RETURNING u.id, u.email, u.created_at, s.attempts`, tokenHash).Scan(&u.ID, &u.Email, &u.CreatedAt, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, 0, ErrNotFound
	}
	return u, attempts, err
}

// PendingSessionUser returns the user of a pending session.
func (s *Store) PendingSessionUser(ctx context.Context, tokenHash []byte) (User, error) {
	var u User
	err := s.db.QueryRow(ctx, `SELECT u.id, u.email, u.created_at FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash=$1 AND s.pending AND s.expires_at > now()`, tokenHash).Scan(&u.ID, &u.Email, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// TwoFactor is what a user has set up. TOTPSecret is sealed.
type TwoFactor struct {
	TOTPSecret   []byte
	TOTPPending  []byte
	RecoveryLeft int
}

func (t TwoFactor) Enabled() bool { return t.TOTPSecret != nil }

func (s *Store) TwoFactor(ctx context.Context, userID int64) (TwoFactor, error) {
	var t TwoFactor
	err := s.db.QueryRow(ctx, `SELECT totp_secret, totp_pending,
		(SELECT count(*) FROM recovery_codes WHERE user_id=$1 AND used_at IS NULL) FROM users WHERE id=$1`, userID).
		Scan(&t.TOTPSecret, &t.TOTPPending, &t.RecoveryLeft)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

func (s *Store) PasswordHash(ctx context.Context, userID int64) (string, error) {
	var hash string
	err := s.db.QueryRow(ctx, `SELECT password_hash FROM users WHERE id=$1`, userID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return hash, err
}

// SetTOTPPending keeps a new sealed secret until a code confirms it.
func (s *Store) SetTOTPPending(ctx context.Context, userID int64, sealed []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET totp_pending=$2 WHERE id=$1`, userID, sealed)
	return err
}

// EnableTOTP makes the pending secret the user's, with the step of the code
// that confirmed it used, and replaces the recovery codes.
func (s *Store) EnableTOTP(ctx context.Context, userID int64, pending []byte, step int64, recoveryHashes [][]byte) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE users SET totp_secret=totp_pending, totp_pending=NULL, totp_last_step=$3
			WHERE id=$1 AND totp_pending=$2`, userID, pending, step)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return replaceRecoveryCodes(ctx, tx, userID, recoveryHashes)
	})
}

// UseTOTPStep marks a time step as used, so its code can't be used again.
// It reports false if that step or a later one was used already.
func (s *Store) UseTOTPStep(ctx context.Context, userID, step int64) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE users SET totp_last_step=$2 WHERE id=$1 AND totp_secret IS NOT NULL AND totp_last_step < $2`, userID, step)
	return tag.RowsAffected() == 1, err
}

// DisableTOTP turns two-factor off and drops the recovery codes.
func (s *Store) DisableTOTP(ctx context.Context, userID int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET totp_secret=NULL, totp_pending=NULL, totp_last_step=0 WHERE id=$1`, userID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, userID)
		return err
	})
}

func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID int64, hashes [][]byte) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error { return replaceRecoveryCodes(ctx, tx, userID, hashes) })
}

func replaceRecoveryCodes(ctx context.Context, tx pgx.Tx, userID int64, hashes [][]byte) error {
	if _, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1`, userID); err != nil {
		return err
	}
	for _, h := range hashes {
		if _, err := tx.Exec(ctx, `INSERT INTO recovery_codes(user_id, code_hash) VALUES ($1, $2)`, userID, h); err != nil {
			return err
		}
	}
	return nil
}

// UseRecoveryCode spends a recovery code; false if it isn't one or was used.
func (s *Store) UseRecoveryCode(ctx context.Context, userID int64, hash []byte) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE recovery_codes SET used_at=now() WHERE id = (
		SELECT id FROM recovery_codes WHERE user_id=$1 AND code_hash=$2 AND used_at IS NULL LIMIT 1)`, userID, hash)
	return tag.RowsAffected() == 1, err
}
