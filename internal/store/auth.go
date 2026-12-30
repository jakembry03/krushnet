package store

import "context"

type AdminUser struct {
	ID       int64
	Username string
	PWHash   string
}

type Session struct {
	TokenHash string
	UserID    int64
	CSRF      string
	Expires   int64
}

func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM admin_users").Scan(&n)
	return n, err
}

func (s *Store) CreateAdmin(ctx context.Context, username, pwHash string) (int64, error) {
	res, err := s.DB.ExecContext(ctx, "INSERT INTO admin_users (username, pw_hash) VALUES (?, ?)", username, pwHash)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) GetAdminByName(ctx context.Context, username string) (AdminUser, error) {
	var u AdminUser
	err := s.DB.QueryRowContext(ctx, "SELECT id, username, pw_hash FROM admin_users WHERE username = ?", username).
		Scan(&u.ID, &u.Username, &u.PWHash)
	return u, notFound(err)
}

func (s *Store) GetAdmin(ctx context.Context, id int64) (AdminUser, error) {
	var u AdminUser
	err := s.DB.QueryRowContext(ctx, "SELECT id, username, pw_hash FROM admin_users WHERE id = ?", id).
		Scan(&u.ID, &u.Username, &u.PWHash)
	return u, notFound(err)
}

func (s *Store) SetAdminPassword(ctx context.Context, id int64, pwHash string) error {
	return checkAffected(s.DB.ExecContext(ctx, "UPDATE admin_users SET pw_hash = ? WHERE id = ?", pwHash, id))
}

func (s *Store) CreateSession(ctx context.Context, se Session) error {
	_, err := s.DB.ExecContext(ctx, "INSERT INTO sessions (token_hash, user_id, csrf, expires) VALUES (?, ?, ?, ?)",
		se.TokenHash, se.UserID, se.CSRF, se.Expires)
	return err
}

func (s *Store) GetSession(ctx context.Context, tokenHash string) (Session, error) {
	var se Session
	err := s.DB.QueryRowContext(ctx, "SELECT token_hash, user_id, csrf, expires FROM sessions WHERE token_hash = ?", tokenHash).
		Scan(&se.TokenHash, &se.UserID, &se.CSRF, &se.Expires)
	return se, notFound(err)
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}

// DeleteUserSessions logs a user out everywhere except the session keepHash (may be "").
func (s *Store) DeleteUserSessions(ctx context.Context, userID int64, keepHash string) error {
	_, err := s.DB.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ? AND token_hash <> ?", userID, keepHash)
	return err
}
