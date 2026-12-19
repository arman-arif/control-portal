package store

import (
	"context"
	"crypto/subtle"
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

// Pending is a login waiting for its second factor.
type Pending struct {
	User             User
	Attempts         int
	EmailCodeHash    []byte
	EmailCodeExpires *time.Time
	WebAuthnSession  []byte
}

// PendingSessionAttempt counts a try at a pending session's second factor
// and returns it, with the number of tries so far, this one included.
func (s *Store) PendingSessionAttempt(ctx context.Context, tokenHash []byte) (Pending, error) {
	var p Pending
	err := s.db.QueryRow(ctx, `UPDATE sessions s SET attempts = s.attempts + 1 FROM users u
		WHERE s.token_hash=$1 AND s.pending AND s.expires_at > now() AND u.id = s.user_id
		RETURNING u.id, u.email, u.created_at, s.attempts, s.email_code_hash, s.email_code_expires, s.webauthn_session`, tokenHash).
		Scan(&p.User.ID, &p.User.Email, &p.User.CreatedAt, &p.Attempts, &p.EmailCodeHash, &p.EmailCodeExpires, &p.WebAuthnSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

// ErrTooSoon means a code was sent too recently, or too many were sent.
var ErrTooSoon = errors.New("too soon")

// SetPendingEmailCode keeps the hash of a code emailed for a pending login:
// at most one every 30 seconds and 5 per login.
func (s *Store) SetPendingEmailCode(ctx context.Context, tokenHash, codeHash []byte, expires time.Time) (User, error) {
	var u User
	err := s.db.QueryRow(ctx, `UPDATE sessions s SET email_code_hash=$2, email_code_expires=$3,
			email_code_sent_at=now(), email_codes_sent = s.email_codes_sent + 1
		FROM users u WHERE s.token_hash=$1 AND s.pending AND s.expires_at > now() AND u.id = s.user_id AND u.email_2fa
			AND s.email_codes_sent < 5 AND (s.email_code_sent_at IS NULL OR s.email_code_sent_at < now() - interval '30 seconds')
		RETURNING u.id, u.email, u.created_at`, tokenHash, codeHash, expires).Scan(&u.ID, &u.Email, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := s.PendingSessionUser(ctx, tokenHash); err != nil {
			return u, err
		}
		return u, ErrTooSoon
	}
	return u, err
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
	Email        bool
	Passkeys     int
	RecoveryLeft int
}

func (t TwoFactor) Enabled() bool { return t.TOTPSecret != nil || t.Email || t.Passkeys > 0 }

func (s *Store) TwoFactor(ctx context.Context, userID int64) (TwoFactor, error) {
	var t TwoFactor
	err := s.db.QueryRow(ctx, `SELECT totp_secret, totp_pending, email_2fa, (SELECT count(*) FROM passkeys WHERE user_id=$1),
		(SELECT count(*) FROM recovery_codes WHERE user_id=$1 AND used_at IS NULL) FROM users WHERE id=$1`, userID).
		Scan(&t.TOTPSecret, &t.TOTPPending, &t.Email, &t.Passkeys, &t.RecoveryLeft)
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

// hasMethod is true when a user has any second factor.
const hasMethod = `(totp_secret IS NOT NULL OR email_2fa OR EXISTS (SELECT 1 FROM passkeys WHERE passkeys.user_id = users.id))`

// turnOn runs set, which turns a method on, and gives the user recovery
// codes if it is their first method. It reports whether it did.
func turnOn(ctx context.Context, tx pgx.Tx, userID int64, recoveryHashes [][]byte, set string, args ...any) (bool, error) {
	var had bool
	if err := tx.QueryRow(ctx, `SELECT `+hasMethod+` FROM users WHERE id=$1 FOR UPDATE`, userID).Scan(&had); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, set, append([]any{userID}, args...)...)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, ErrNotFound
	}
	if had {
		return false, nil
	}
	return true, replaceRecoveryCodes(ctx, tx, userID, recoveryHashes)
}

// turnOff runs set, which turns a method off, and drops the recovery codes
// if no method is left.
func (s *Store) turnOff(ctx context.Context, userID int64, set string, args ...any) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, set, append([]any{userID}, args...)...)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id=$1
			AND NOT (SELECT `+hasMethod+` FROM users WHERE id=$1)`, userID)
		return err
	})
}

// SetTOTPPending keeps a new sealed secret until a code confirms it.
func (s *Store) SetTOTPPending(ctx context.Context, userID int64, sealed []byte) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET totp_pending=$2 WHERE id=$1`, userID, sealed)
	return err
}

// EnableTOTP makes the pending secret the user's, with the step of the code
// that confirmed it used. It reports whether recovery codes were made.
func (s *Store) EnableTOTP(ctx context.Context, userID int64, pending []byte, step int64, recoveryHashes [][]byte) (bool, error) {
	var made bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		made, err = turnOn(ctx, tx, userID, recoveryHashes, `UPDATE users SET totp_secret=totp_pending, totp_pending=NULL,
			totp_last_step=$3 WHERE id=$1 AND totp_pending=$2`, pending, step)
		return err
	})
	return made, err
}

// UseTOTPStep marks a time step as used, so its code can't be used again.
// It reports false if that step or a later one was used already.
func (s *Store) UseTOTPStep(ctx context.Context, userID, step int64) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE users SET totp_last_step=$2 WHERE id=$1 AND totp_secret IS NOT NULL AND totp_last_step < $2`, userID, step)
	return tag.RowsAffected() == 1, err
}

func (s *Store) DisableTOTP(ctx context.Context, userID int64) error {
	return s.turnOff(ctx, userID, `UPDATE users SET totp_secret=NULL, totp_pending=NULL, totp_last_step=0 WHERE id=$1`)
}

// SetEmailSetupCode keeps the hash of a code emailed to turn email codes on.
func (s *Store) SetEmailSetupCode(ctx context.Context, userID int64, codeHash []byte, expires time.Time) error {
	_, err := s.db.Exec(ctx, `UPDATE users SET email_code_hash=$2, email_code_expires=$3, email_code_attempts=0 WHERE id=$1`,
		userID, codeHash, expires)
	return err
}

// ErrWrongCode means a code didn't match, or expired, or had too many tries.
var ErrWrongCode = errors.New("wrong code")

// EnableEmail2FA turns email codes on if codeHash is the code emailed for
// it, within its time and 5 tries. It reports whether recovery codes were
// made.
func (s *Store) EnableEmail2FA(ctx context.Context, userID int64, codeHash []byte, recoveryHashes [][]byte) (bool, error) {
	// The try is counted first, outside the change, so it stays counted.
	var stored []byte
	var expires *time.Time
	var attempts int
	if err := s.db.QueryRow(ctx, `UPDATE users SET email_code_attempts = email_code_attempts + 1 WHERE id=$1
		RETURNING email_code_hash, email_code_expires, email_code_attempts`, userID).Scan(&stored, &expires, &attempts); err != nil {
		return false, err
	}
	if stored == nil || expires == nil || time.Now().After(*expires) || attempts > 5 ||
		subtle.ConstantTimeCompare(stored, codeHash) != 1 {
		return false, ErrWrongCode
	}
	var made bool
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
		made, err = turnOn(ctx, tx, userID, recoveryHashes,
			`UPDATE users SET email_2fa=true, email_code_hash=NULL, email_code_expires=NULL WHERE id=$1 AND email_code_hash=$2`, codeHash)
		return err
	})
	if errors.Is(err, ErrNotFound) {
		return false, ErrWrongCode // used by a request at the same time
	}
	return made, err
}

func (s *Store) DisableEmail2FA(ctx context.Context, userID int64) error {
	return s.turnOff(ctx, userID, `UPDATE users SET email_2fa=false, email_code_hash=NULL, email_code_expires=NULL WHERE id=$1`)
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
