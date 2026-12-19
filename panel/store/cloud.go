package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// CloudAccount is an account's saved API credentials at a cloud provider.
type CloudAccount struct {
	ID          int64     `json:"id"`
	Provider    string    `json:"provider"`
	Name        string    `json:"name"`
	Credentials []byte    `json:"-"` // sealed JSON
	Servers     int       `json:"servers"`
	CreatedAt   time.Time `json:"created_at"`
}

const cloudAccountCols = `c.id, c.provider, c.name, c.credentials, c.created_at,
	(SELECT count(*) FROM servers s WHERE s.cloud_account_id = c.id)`

func scanCloudAccount(row pgx.Row) (CloudAccount, error) {
	var c CloudAccount
	err := row.Scan(&c.ID, &c.Provider, &c.Name, &c.Credentials, &c.CreatedAt, &c.Servers)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *Store) CreateCloudAccount(ctx context.Context, userID int64, provider, name string, sealed []byte) (CloudAccount, error) {
	var id int64
	if err := s.db.QueryRow(ctx, `INSERT INTO cloud_accounts(user_id, provider, name, credentials) VALUES ($1, $2, $3, $4) RETURNING id`,
		userID, provider, name, sealed).Scan(&id); err != nil {
		return CloudAccount{}, err
	}
	return s.GetCloudAccount(ctx, userID, id)
}

func (s *Store) GetCloudAccount(ctx context.Context, userID, id int64) (CloudAccount, error) {
	return scanCloudAccount(s.db.QueryRow(ctx, `SELECT `+cloudAccountCols+` FROM cloud_accounts c WHERE c.id=$1 AND c.user_id=$2`, id, userID))
}

func (s *Store) ListCloudAccounts(ctx context.Context, userID int64) ([]CloudAccount, error) {
	rows, err := s.db.Query(ctx, `SELECT `+cloudAccountCols+` FROM cloud_accounts c WHERE c.user_id=$1 ORDER BY c.name, c.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudAccount{}
	for rows.Next() {
		c, err := scanCloudAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteCloudAccount(ctx context.Context, userID, id int64) error {
	_, err := s.db.Exec(ctx, `DELETE FROM cloud_accounts WHERE id=$1 AND user_id=$2`, id, userID)
	return err
}

// SetServerCloud records what a server is at its provider.
func (s *Store) SetServerCloud(ctx context.Context, serverID, accountID int64, provider, cloudID, region, size string) error {
	_, err := s.db.Exec(ctx, `UPDATE servers SET cloud_account_id=$2, cloud_provider=$3, cloud_id=$4, cloud_region=$5, cloud_size=$6 WHERE id=$1`,
		serverID, accountID, provider, cloudID, region, size)
	return err
}
