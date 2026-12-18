package store

import (
	"context"
	"time"
)

// AlertServer is a linked server as the alert checks see it.
type AlertServer struct {
	ID         int64
	UserID     int64
	OwnerEmail string
	Name       string
	CPUs       int
	LinkedAt   *time.Time
	LastSeenAt *time.Time
}

// AlertServers lists every linked server, with its owner's email.
func (s *Store) AlertServers(ctx context.Context) ([]AlertServer, error) {
	rows, err := s.db.Query(ctx, `SELECT s.id, s.user_id, u.email, s.name, s.cpus, s.linked_at, s.last_seen_at
		FROM servers s JOIN users u ON u.id=s.user_id WHERE s.agent_secret_hash IS NOT NULL ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertServer
	for rows.Next() {
		var a AlertServer
		if err := rows.Scan(&a.ID, &a.UserID, &a.OwnerEmail, &a.Name, &a.CPUs, &a.LinkedAt, &a.LastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertState is an alert that was sent and hasn't recovered.
type AlertState struct {
	ServerID   int64
	Kind       string
	Key        string
	Detail     string
	NotifiedAt time.Time
}

// OpenAlerts lists a server's open alerts.
func (s *Store) OpenAlerts(ctx context.Context, serverID int64) ([]AlertState, error) {
	rows, err := s.db.Query(ctx, `SELECT server_id, kind, key, detail, notified_at FROM alert_states WHERE server_id=$1`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertState
	for rows.Next() {
		var a AlertState
		if err := rows.Scan(&a.ServerID, &a.Kind, &a.Key, &a.Detail, &a.NotifiedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// OpenAlert records that an alert's email was sent.
func (s *Store) OpenAlert(ctx context.Context, a AlertState) error {
	_, err := s.db.Exec(ctx, `INSERT INTO alert_states(server_id, kind, key, detail) VALUES ($1, $2, $3, $4)
		ON CONFLICT (server_id, kind, key) DO NOTHING`, a.ServerID, a.Kind, a.Key, a.Detail)
	return err
}

// CloseAlert forgets an alert, once it recovered.
func (s *Store) CloseAlert(ctx context.Context, serverID int64, kind, key string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM alert_states WHERE server_id=$1 AND kind=$2 AND key=$3`, serverID, kind, key)
	return err
}
