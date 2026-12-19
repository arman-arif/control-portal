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
	// AllServers off limits the member to ServerIDs.
	AllServers bool    `json:"all_servers"`
	ServerIDs  []int64 `json:"server_ids"`
}

// TeamMembers lists an account's owner, then its members.
func (s *Store) TeamMembers(ctx context.Context, accountID int64) ([]Member, error) {
	rows, err := s.db.Query(ctx, `SELECT u.id, u.email, COALESCE(tm.role, 'owner'),
			(SELECT `+hasMethod+` FROM users WHERE users.id = u.id), COALESCE(tm.created_at, u.created_at),
			COALESCE(tm.all_servers, true),
			COALESCE((SELECT array_agg(ms.server_id ORDER BY ms.server_id) FROM member_servers ms WHERE ms.user_id = u.id), '{}')
		FROM users u LEFT JOIN team_members tm ON tm.user_id = u.id
		WHERE u.id = $1 OR tm.account_id = $1
		ORDER BY tm.created_at NULLS FIRST, u.id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Member, error) {
		var m Member
		err := row.Scan(&m.ID, &m.Email, &m.Role, &m.TwoFactor, &m.CreatedAt, &m.AllServers, &m.ServerIDs)
		return m, err
	})
}

// Invite is a pending invitation to a team.
type Invite struct {
	ID         int64  `json:"id"`
	AccountID  int64  `json:"-"`
	Email      string `json:"email"`
	Role       string `json:"role"`
	OwnerEmail string `json:"team,omitempty"`
	// ServerIDs limits the person to these servers; nil is all servers.
	ServerIDs []int64   `json:"server_ids"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// CreateInvite invites email to an account, replacing an earlier invite
// to the same address (and so its link).
// serverIDs limits the person to those of the account's servers; nil is all.
func (s *Store) CreateInvite(ctx context.Context, accountID int64, email, role string, serverIDs []int64, tokenHash []byte, invitedBy int64, expires time.Time) (Invite, error) {
	inv := Invite{AccountID: accountID, Email: email, Role: role, ExpiresAt: expires}
	var limit any // NULL unless limited: a nil slice must not become '{}'
	if serverIDs != nil {
		limit = serverIDs
	}
	err := s.db.QueryRow(ctx, `INSERT INTO team_invites(account_id, email, role, token_hash, invited_by, expires_at, server_ids)
		VALUES ($1, $2, $3, $4, $5, $6,
			CASE WHEN $7::bigint[] IS NULL THEN NULL ELSE
				(SELECT COALESCE(array_agg(id ORDER BY id), '{}') FROM servers WHERE user_id=$1 AND id = ANY($7::bigint[])) END)
		ON CONFLICT (account_id, email) DO UPDATE SET role=EXCLUDED.role, token_hash=EXCLUDED.token_hash,
			invited_by=EXCLUDED.invited_by, expires_at=EXCLUDED.expires_at, server_ids=EXCLUDED.server_ids, created_at=now()
		RETURNING id, created_at, server_ids`, accountID, email, role, tokenHash, invitedBy, expires, limit).
		Scan(&inv.ID, &inv.CreatedAt, &inv.ServerIDs)
	return inv, err
}

func (s *Store) ListInvites(ctx context.Context, accountID int64) ([]Invite, error) {
	rows, err := s.db.Query(ctx, `SELECT id, account_id, email, role, expires_at, created_at, server_ids FROM team_invites
		WHERE account_id=$1 AND expires_at > now() ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Invite, error) {
		var i Invite
		err := row.Scan(&i.ID, &i.AccountID, &i.Email, &i.Role, &i.ExpiresAt, &i.CreatedAt, &i.ServerIDs)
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
			RETURNING account_id, email, role, invited_by, server_ids`, tokenHash).
			Scan(&inv.AccountID, &inv.Email, &inv.Role, &invitedBy, &inv.ServerIDs)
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
		u.AccountID, u.Role, u.Limited = inv.AccountID, inv.Role, inv.ServerIDs != nil
		if err := tx.QueryRow(ctx, `SELECT require_2fa FROM users WHERE id=$1`, inv.AccountID).Scan(&u.Must2FA); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO team_members(user_id, account_id, role, invited_by, all_servers) VALUES ($1, $2, $3, $4, $5)`,
			u.ID, inv.AccountID, inv.Role, invitedBy, !u.Limited); err != nil {
			return err
		}
		return setMemberServers(ctx, tx, inv.AccountID, u.ID, inv.ServerIDs)
	})
	return u, err
}

// SetMemberRole changes a member's role; the owner has no row to change.
func (s *Store) SetMemberRole(ctx context.Context, accountID, userID int64, role string) error {
	// An admin has all servers.
	tag, err := s.db.Exec(ctx, `UPDATE team_members SET role=$3, all_servers = all_servers OR $3 = 'admin'
		WHERE account_id=$1 AND user_id=$2`, accountID, userID, role)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// RequireTwoFactor reports whether an account requires two-factor login.
func (s *Store) RequireTwoFactor(ctx context.Context, accountID int64) (bool, error) {
	var on bool
	err := s.db.QueryRow(ctx, `SELECT require_2fa FROM users WHERE id=$1`, accountID).Scan(&on)
	return on, err
}

// ErrNoTwoFactor means the owner has no two-factor login of their own.
var ErrNoTwoFactor = errors.New("no two-factor login")

// SetRequireTwoFactor turns the requirement on or off. Turning it on needs
// the owner to have two-factor login, so they can't lock themselves into
// the setup screen.
func (s *Store) SetRequireTwoFactor(ctx context.Context, accountID int64, on bool) error {
	tag, err := s.db.Exec(ctx, `UPDATE users SET require_2fa=$2 WHERE id=$1 AND (NOT $2 OR `+hasMethod+`)`, accountID, on)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNoTwoFactor
	}
	return err
}

// ErrAdminAllServers means a limit was asked for an admin.
var ErrAdminAllServers = errors.New("admins have all servers")

// SetMemberServers limits a member to some of the account's servers, or
// with nil lifts the limit.
func (s *Store) SetMemberServers(ctx context.Context, accountID, userID int64, serverIDs []int64) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var role string
		err := tx.QueryRow(ctx, `UPDATE team_members SET all_servers=$3 WHERE account_id=$1 AND user_id=$2 RETURNING role`,
			accountID, userID, serverIDs == nil).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		if role == "admin" && serverIDs != nil {
			return ErrAdminAllServers
		}
		return setMemberServers(ctx, tx, accountID, userID, serverIDs)
	})
}

func setMemberServers(ctx context.Context, tx pgx.Tx, accountID, userID int64, serverIDs []int64) error {
	if _, err := tx.Exec(ctx, `DELETE FROM member_servers WHERE user_id=$1`, userID); err != nil {
		return err
	}
	if len(serverIDs) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO member_servers(user_id, server_id)
		SELECT $2, id FROM servers WHERE user_id=$1 AND id = ANY($3)`, accountID, userID, serverIDs)
	return err
}

// MemberServers returns the servers a limited member may use.
func (s *Store) MemberServers(ctx context.Context, userID int64) (map[int64]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT server_id FROM member_servers WHERE user_id=$1`, userID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set, err
}

// ResourceTables are the tables whose rows belong to one server, by the
// name they have in routes.
var ResourceTables = map[string]string{
	"sites": "sites", "databases": "databases", "database-users": "database_users",
	"backups": "backups", "cron": "cron_jobs", "jobs": "jobs", "workers": "workers",
}

// ResourceServer returns the server a site, database, database user,
// backup, cron job or job is on; nil for a backup whose server is gone.
func (s *Store) ResourceServer(ctx context.Context, accountID int64, kind string, id int64) (*int64, error) {
	table, ok := ResourceTables[kind]
	if !ok {
		return nil, errors.New("unknown resource " + kind)
	}
	var serverID *int64
	err := s.db.QueryRow(ctx, `SELECT server_id FROM `+table+` WHERE user_id=$1 AND id=$2`, accountID, id).Scan(&serverID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return serverID, err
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
