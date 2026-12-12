// Package session persists conversations in SQLite so they can be resumed,
// including with a different model.
package session

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/fantasy"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("session not found")

const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	id         TEXT PRIMARY KEY,
	title      TEXT NOT NULL,
	cwd        TEXT NOT NULL,
	model      TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	body       TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS messages_session ON messages(session_id, id);
`

type Info struct {
	ID        string
	Title     string
	CWD       string
	Model     string
	UpdatedAt time.Time
}

type Store struct {
	db *sql.DB
}

// DefaultPath returns $XDG_DATA_HOME/yolo/yolo.db, or ~/.local/share/yolo/yolo.db.
func DefaultPath() (string, error) {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "yolo", "yolo.db"), nil
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Create starts a session. The title is the first line of firstPrompt.
func (s *Store) Create(model, cwd, firstPrompt string) (string, error) {
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])
	now := time.Now().Unix()
	_, err := s.db.Exec(
		`INSERT INTO sessions (id, title, cwd, model, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, title(firstPrompt), cwd, model, now, now)
	return id, err
}

func title(prompt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	if r := []rune(line); len(r) > 60 {
		return string(r[:60])
	}
	return line
}

// Append stores msgs at the end of the session and records the model used.
func (s *Store) Append(id, model string, msgs []fantasy.Message) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range msgs {
		body, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("encode message: %w", err)
		}
		if _, err := tx.Exec(`INSERT INTO messages (session_id, body) VALUES (?, ?)`, id, string(body)); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`UPDATE sessions SET model = ?, updated_at = ? WHERE id = ?`, model, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (s *Store) Messages(id string) ([]fantasy.Message, error) {
	rows, err := s.db.Query(`SELECT body FROM messages WHERE session_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []fantasy.Message
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var m fantasy.Message
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			return nil, fmt.Errorf("decode message: %w", err)
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

func (s *Store) Get(id string) (Info, error) {
	return s.one(`SELECT id, title, cwd, model, updated_at FROM sessions WHERE id = ?`, id)
}

// Latest returns the most recently updated session started in cwd.
func (s *Store) Latest(cwd string) (Info, error) {
	return s.one(`SELECT id, title, cwd, model, updated_at FROM sessions
		WHERE cwd = ? ORDER BY updated_at DESC, rowid DESC LIMIT 1`, cwd)
}

func (s *Store) one(query string, args ...any) (Info, error) {
	var info Info
	var updated int64
	err := s.db.QueryRow(query, args...).Scan(&info.ID, &info.Title, &info.CWD, &info.Model, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	info.UpdatedAt = time.Unix(updated, 0)
	return info, err
}

func (s *Store) List(limit int) ([]Info, error) {
	rows, err := s.db.Query(`SELECT id, title, cwd, model, updated_at FROM sessions
		ORDER BY updated_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Info
	for rows.Next() {
		var info Info
		var updated int64
		if err := rows.Scan(&info.ID, &info.Title, &info.CWD, &info.Model, &updated); err != nil {
			return nil, err
		}
		info.UpdatedAt = time.Unix(updated, 0)
		out = append(out, info)
	}
	return out, rows.Err()
}
