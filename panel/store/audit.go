package store

import (
	"context"
	"encoding/json"
	"time"
)

type actorKey struct{}

// WithActor marks ctx as acting for a person, so jobs created with it
// record who started them.
func WithActor(ctx context.Context, userID int64) context.Context {
	return context.WithValue(ctx, actorKey{}, userID)
}

// actorFrom is the person ctx acts for, or nil for the panel itself.
func actorFrom(ctx context.Context) *int64 {
	if id, ok := ctx.Value(actorKey{}).(int64); ok {
		return &id
	}
	return nil
}

type AuditEntry struct {
	ID         int64             `json:"id"`
	AccountID  int64             `json:"-"`
	ActorID    *int64            `json:"actor_id"`
	ActorEmail string            `json:"actor_email"`
	Action     string            `json:"action"`
	Target     map[string]string `json:"target"`
	Status     int               `json:"status"`
	IP         string            `json:"ip"`
	UserAgent  string            `json:"user_agent"`
	CreatedAt  time.Time         `json:"created_at"`
}

func (s *Store) AddAudit(ctx context.Context, e AuditEntry) error {
	if e.Target == nil {
		e.Target = map[string]string{}
	}
	target, _ := json.Marshal(e.Target)
	_, err := s.db.Exec(ctx, `INSERT INTO audit_log(account_id, actor_id, actor_email, action, target, status, ip, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, e.AccountID, e.ActorID, e.ActorEmail, e.Action, target, e.Status, e.IP, e.UserAgent)
	return err
}

// AuditFilter narrows a listing. Before pages back from an entry id.
type AuditFilter struct {
	ActorID int64
	Before  int64
	Limit   int
}

// ListAudit lists an account's entries, newest first.
func (s *Store) ListAudit(ctx context.Context, accountID int64, f AuditFilter) ([]AuditEntry, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}
	rows, err := s.db.Query(ctx, `SELECT id, actor_id, actor_email, action, target, status, ip, user_agent, created_at
		FROM audit_log WHERE account_id=$1 AND ($2 = 0 OR actor_id=$2) AND ($3 = 0 OR id < $3)
		ORDER BY id DESC LIMIT $4`, accountID, f.ActorID, f.Before, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var target []byte
		if err := rows.Scan(&e.ID, &e.ActorID, &e.ActorEmail, &e.Action, &target, &e.Status, &e.IP, &e.UserAgent, &e.CreatedAt); err != nil {
			return nil, err
		}
		json.Unmarshal(target, &e.Target)
		e.AccountID = accountID
		out = append(out, e)
	}
	return out, rows.Err()
}

// AuditActors lists the people who appear in an account's log.
func (s *Store) AuditActors(ctx context.Context, accountID int64) ([]AuditEntry, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT ON (actor_id) actor_id, actor_email FROM audit_log
		WHERE account_id=$1 AND actor_id IS NOT NULL ORDER BY actor_id, id DESC`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ActorID, &e.ActorEmail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// PruneAudit deletes entries older than before.
func (s *Store) PruneAudit(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.db.Exec(ctx, `DELETE FROM audit_log WHERE created_at < $1`, before)
	return tag.RowsAffected(), err
}
