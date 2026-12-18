package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// SMTP is how the panel sends email for an account. The password is sealed
// and never part of this struct.
type SMTP struct {
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	TLSMode     string    `json:"tls_mode"`
	Username    string    `json:"username"`
	HasPassword bool      `json:"has_password"`
	From        string    `json:"from"`
	AlertEmail  string    `json:"alert_email"`
	UpdatedAt   time.Time `json:"updated_at"`
	Alerts      Alerts    `json:"alerts"`
}

// Alerts says which alerts an account gets.
type Alerts struct {
	Offline bool `json:"offline"`
	Disk    bool `json:"disk"`
	Load    bool `json:"load"`
	Cert    bool `json:"cert"`
}

func (s *Store) GetSMTP(ctx context.Context, userID int64) (SMTP, error) {
	var m SMTP
	err := s.db.QueryRow(ctx, `SELECT host, port, tls_mode, username, password IS NOT NULL, from_address, alert_email, updated_at,
			alert_offline, alert_disk, alert_load, alert_cert
		FROM smtp_settings WHERE user_id=$1`, userID).
		Scan(&m.Host, &m.Port, &m.TLSMode, &m.Username, &m.HasPassword, &m.From, &m.AlertEmail, &m.UpdatedAt,
			&m.Alerts.Offline, &m.Alerts.Disk, &m.Alerts.Load, &m.Alerts.Cert)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, ErrNotFound
	}
	return m, err
}

// SMTPPassword returns the sealed password, or nil when there is none.
func (s *Store) SMTPPassword(ctx context.Context, userID int64) ([]byte, error) {
	var sealed []byte
	err := s.db.QueryRow(ctx, `SELECT password FROM smtp_settings WHERE user_id=$1`, userID).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sealed, err
}

// SaveSMTP stores the settings. keepPassword keeps the saved password;
// otherwise sealedPassword replaces it (nil for none).
func (s *Store) SaveSMTP(ctx context.Context, userID int64, m SMTP, keepPassword bool, sealedPassword []byte) error {
	_, err := s.db.Exec(ctx, `INSERT INTO smtp_settings(user_id, host, port, tls_mode, username, password, from_address, alert_email,
			alert_offline, alert_disk, alert_load, alert_cert)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $10, $11, $12, $13)
		ON CONFLICT (user_id) DO UPDATE SET host=EXCLUDED.host, port=EXCLUDED.port, tls_mode=EXCLUDED.tls_mode,
			username=EXCLUDED.username, from_address=EXCLUDED.from_address, alert_email=EXCLUDED.alert_email, updated_at=now(),
			alert_offline=EXCLUDED.alert_offline, alert_disk=EXCLUDED.alert_disk, alert_load=EXCLUDED.alert_load, alert_cert=EXCLUDED.alert_cert,
			password=CASE WHEN $9 THEN smtp_settings.password ELSE EXCLUDED.password END`,
		userID, m.Host, m.Port, m.TLSMode, m.Username, sealedPassword, m.From, m.AlertEmail, keepPassword,
		m.Alerts.Offline, m.Alerts.Disk, m.Alerts.Load, m.Alerts.Cert)
	return err
}

func (s *Store) DeleteSMTP(ctx context.Context, userID int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM smtp_settings WHERE user_id=$1`, userID)
	return err
}
