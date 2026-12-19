package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Member is someone on a team, the owner included.
type Member struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	Role      string    `json:"role"`
	TwoFactor bool      `json:"two_factor"`
	CreatedAt time.Time `json:"created_at"`
}

// TeamMembers lists an account's owner, then its members.
func (s *Store) TeamMembers(ctx context.Context, accountID int64) ([]Member, error) {
	rows, err := s.db.Query(ctx, `SELECT u.id, u.email, COALESCE(tm.role, 'owner'),
			(SELECT `+hasMethod+` FROM users WHERE users.id = u.id), COALESCE(tm.created_at, u.created_at)
		FROM users u LEFT JOIN team_members tm ON tm.user_id = u.id
		WHERE u.id = $1 OR tm.account_id = $1
		ORDER BY tm.created_at NULLS FIRST, u.id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Member, error) {
		var m Member
		err := row.Scan(&m.ID, &m.Email, &m.Role, &m.TwoFactor, &m.CreatedAt)
		return m, err
	})
}

// Invite is a pending invitation to a team.
type Invite struct {
	ID         int64     `json:"id"`
	AccountID  int64     `json:"-"`
	Email      string    `json:"email"`
	Role       string    `json:"role"`
	OwnerEmail string    `json:"team,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
	CreatedAt  time.Time `json:"created_at"`
}

// CreateInvite invites email to an account, replacing an earlier invite
// to the same address (and so its link).
func (s *Store) CreateInvite(ctx context.Context, accountID int64, email, role string, tokenHash []byte, invitedBy int64, expires time.Time) (Invite, error) {
	inv := Invite{AccountID: accountID, Email: email, Role: role, ExpiresAt: expires}
	err := s.db.QueryRow(ctx, `INSERT INTO team_invites(account_id, email, role, token_hash, invited_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (account_id, email) DO UPDATE SET role=EXCLUDED.role, token_hash=EXCLUDED.token_hash,
			invited_by=EXCLUDED.invited_by, expires_at=EXCLUDED.expires_at, created_at=now()
		RETURNING id, created_at`, accountID, email, role, tokenHash, invitedBy, expires).Scan(&inv.ID, &inv.CreatedAt)
	return inv, err
}

func (s *Store) ListInvites(ctx context.Context, accountID int64) ([]Invite, error) {
	rows, err := s.db.Query(ctx, `SELECT id, account_id, email, role, expires_at, created_at FROM team_invites
		WHERE account_id=$1 AND expires_at > now() ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Invite, error) {
		var i Invite
		err := row.Scan(&i.ID, &i.AccountID, &i.Email, &i.Role, &i.ExpiresAt, &i.CreatedAt)
		return i, err
	})
}

func (s *Store) DeleteInvite(ctx context.Context, accountID, id int64) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM team_invites WHERE account_id=$1 AND id=$2`, accountID, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// InviteByToken finds a current invite by its token's hash.
func (s *Store) InviteByToken(ctx context.Context, tokenHash []byte) (Invite, error) {
	var i Invite
	err := s.db.QueryRow(ctx, `SELECT i.id, i.account_id, i.email, i.role, u.email, i.expires_at, i.created_at
		FROM team_invites i JOIN users u ON u.id = i.account_id
		WHERE i.token_hash=$1 AND i.expires_at > now()`, tokenHash).
		Scan(&i.ID, &i.AccountID, &i.Email, &i.Role, &i.OwnerEmail, &i.ExpiresAt, &i.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, ErrNotFound
	}
	return i, err
}

// AcceptInvite makes the invited person's account and adds it to the team,
// once: the invite is used up.
func (s *Store) AcceptInvite(ctx context.Context, tokenHash []byte, passwordHash string) (User, error) {
	var u User
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var inv Invite
		var invitedBy *int64
		err := tx.QueryRow(ctx, `DELETE FROM team_invites WHERE token_hash=$1 AND expires_at > now()
			RETURNING account_id, email, role, invited_by`, tokenHash).Scan(&inv.AccountID, &inv.Email, &inv.Role, &invitedBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `INSERT INTO users(email, password_hash) VALUES ($1, $2) RETURNING id, email, created_at`,
			inv.Email, passwordHash).Scan(&u.ID, &u.Email, &u.CreatedAt)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrEmailTaken
		} else if err != nil {
			return err
		}
		u.AccountID, u.Role = inv.AccountID, inv.Role
		_, err = tx.Exec(ctx, `INSERT INTO team_members(user_id, account_id, role, invited_by) VALUES ($1, $2, $3, $4)`,
			u.ID, inv.AccountID, inv.Role, invitedBy)
		return err
	})
	return u, err
}

// SetMemberRole changes a member's role; the owner has no row to change.
func (s *Store) SetMemberRole(ctx context.Context, accountID, userID int64, role string) error {
	tag, err := s.db.Exec(ctx, `UPDATE team_members SET role=$3 WHERE account_id=$1 AND user_id=$2`, accountID, userID, role)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// RemoveMember deletes a member's user: it only ever worked on the team's
// account, so nothing else is lost. History keeps their email.
func (s *Store) RemoveMember(ctx context.Context, accountID, userID int64) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM users WHERE id=$2 AND id IN (SELECT user_id FROM team_members WHERE account_id=$1)`,
		accountID, userID)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) UserEmail(ctx context.Context, id int64) (string, error) {
	var email string
	err := s.db.QueryRow(ctx, `SELECT email FROM users WHERE id=$1`, id).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return email, err
}
