package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrInUse means a row can't be removed while others refer to it.
var ErrInUse = errors.New("still in use")

// Destination is an S3-compatible bucket that holds backups. Its secret key
// is sealed and never part of this struct.
type Destination struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Endpoint  string    `json:"endpoint"`
	Secure    bool      `json:"secure"`
	Region    string    `json:"region"`
	Bucket    string    `json:"bucket"`
	Prefix    string    `json:"prefix"`
	PathStyle bool      `json:"path_style"`
	AccessKey string    `json:"access_key"`
	Backups   int       `json:"backups"` // how many backups it holds
	CreatedAt time.Time `json:"created_at"`
}

const destinationCols = `d.id, d.name, d.endpoint, d.secure, d.region, d.bucket, d.prefix, d.path_style, d.access_key,
	(SELECT count(*) FROM backups b WHERE b.destination_id = d.id), d.created_at`

func scanDestination(row pgx.Row) (Destination, error) {
	var d Destination
	err := row.Scan(&d.ID, &d.Name, &d.Endpoint, &d.Secure, &d.Region, &d.Bucket, &d.Prefix, &d.PathStyle, &d.AccessKey, &d.Backups, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Store) ListDestinations(ctx context.Context, userID int64) ([]Destination, error) {
	rows, err := s.db.Query(ctx, `SELECT `+destinationCols+` FROM storage_destinations d WHERE d.user_id=$1 ORDER BY d.name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Destination{}
	for rows.Next() {
		d, err := scanDestination(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

func (s *Store) GetDestination(ctx context.Context, userID, id int64) (Destination, error) {
	return scanDestination(s.db.QueryRow(ctx, `SELECT `+destinationCols+` FROM storage_destinations d WHERE d.id=$1 AND d.user_id=$2`, id, userID))
}

// CreateDestination stores a destination with its sealed secret key. It
// returns ErrNameTaken when the user already has one of that name.
func (s *Store) CreateDestination(ctx context.Context, userID int64, d Destination, sealedSecret []byte) (Destination, error) {
	var id int64
	err := s.db.QueryRow(ctx, `INSERT INTO storage_destinations(user_id, name, endpoint, secure, region, bucket, prefix, path_style, access_key, secret_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		userID, d.Name, d.Endpoint, d.Secure, d.Region, d.Bucket, d.Prefix, d.PathStyle, d.AccessKey, sealedSecret).Scan(&id)
	if uniqueViolation(err) != "" {
		return Destination{}, ErrNameTaken
	} else if err != nil {
		return Destination{}, err
	}
	return s.GetDestination(ctx, userID, id)
}

// DeleteDestination removes a destination that holds no backups, or returns
// ErrInUse.
func (s *Store) DeleteDestination(ctx context.Context, userID, id int64) error {
	tag, err := s.db.Exec(ctx, `DELETE FROM storage_destinations WHERE id=$1 AND user_id=$2`, id, userID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return ErrInUse
	} else if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DestinationSecret returns the sealed secret key of a destination, for the
// job runner to add to a job when it sends it.
func (s *Store) DestinationSecret(ctx context.Context, id int64) ([]byte, error) {
	var sealed []byte
	err := s.db.QueryRow(ctx, `SELECT secret_key FROM storage_destinations WHERE id=$1`, id).Scan(&sealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sealed, err
}
