package store

import "context"

// KeelUsers lists the names of the login users Keel created on a server.
func (s *Store) KeelUsers(ctx context.Context, userID, serverID int64) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT name FROM server_users WHERE user_id=$1 AND server_id=$2`, userID, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// AddKeelUser records a login user Keel created. A row left from a user
// deleted by hand and made again is kept.
func (s *Store) AddKeelUser(ctx context.Context, userID, serverID int64, name string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO server_users(user_id, server_id, name) VALUES ($1, $2, $3)
		ON CONFLICT (server_id, name) DO NOTHING`, userID, serverID, name)
	return err
}

func (s *Store) DeleteKeelUser(ctx context.Context, serverID int64, name string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM server_users WHERE server_id=$1 AND name=$2`, serverID, name)
	return err
}
