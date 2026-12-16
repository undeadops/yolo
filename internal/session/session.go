// Package session persists conversations in SQLite so they can be resumed,
// including with a different model.
package session

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
CREATE TABLE IF NOT EXISTS summaries (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	through_id INTEGER NOT NULL,
	body       TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS summaries_session ON summaries(session_id, id);
`

type Info struct {
	ID            string
	Title         string
	CWD           string
	Model         string
	UpdatedAt     time.Time
	ContextTokens int // size of the conversation at its last request; 0 if unknown
}

type Store struct {
	db        *sql.DB
	imagesDir string // images live here as files, so message rows stay small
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
	for column, definition := range map[string]string{
		"context_tokens": "INTEGER NOT NULL DEFAULT 0",
		"pruned_through": "INTEGER NOT NULL DEFAULT 0",
	} {
		if err := addColumn(db, "sessions", column, definition); err != nil {
			db.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
	}
	return &Store{db: db, imagesDir: filepath.Join(filepath.Dir(path), "images")}, nil
}

// addColumn adds a column to a table that may predate it. SQLite has no
// "ADD COLUMN IF NOT EXISTS".
func addColumn(db *sql.DB, table, column, definition string) error {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return err
	}
	has := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		has = has || name == column
	}
	rows.Close()
	if has {
		return nil
	}
	_, err = db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition))
	return err
}

// DataDir is the folder holding the database and the files kept beside it.
func (s *Store) DataDir() string { return filepath.Dir(s.imagesDir) }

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
		m, err := s.externalize(m)
		if err != nil {
			return fmt.Errorf("save image: %w", err)
		}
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
		msgs = append(msgs, s.rehydrate(m))
	}
	return msgs, rows.Err()
}

func (s *Store) Get(id string) (Info, error) {
	return s.one(`SELECT id, title, cwd, model, updated_at, context_tokens FROM sessions WHERE id = ?`, id)
}

// Latest returns the most recently updated session started in cwd.
func (s *Store) Latest(cwd string) (Info, error) {
	return s.one(`SELECT id, title, cwd, model, updated_at, context_tokens FROM sessions
		WHERE cwd = ? ORDER BY updated_at DESC, rowid DESC LIMIT 1`, cwd)
}

func (s *Store) one(query string, args ...any) (Info, error) {
	var info Info
	var updated int64
	err := s.db.QueryRow(query, args...).Scan(&info.ID, &info.Title, &info.CWD, &info.Model, &updated, &info.ContextTokens)
	if errors.Is(err, sql.ErrNoRows) {
		return Info{}, ErrNotFound
	}
	info.UpdatedAt = time.Unix(updated, 0)
	return info, err
}

func (s *Store) List(limit int) ([]Info, error) {
	rows, err := s.db.Query(`SELECT id, title, cwd, model, updated_at, context_tokens FROM sessions
		ORDER BY updated_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Info
	for rows.Next() {
		var info Info
		var updated int64
		if err := rows.Scan(&info.ID, &info.Title, &info.CWD, &info.Model, &updated, &info.ContextTokens); err != nil {
			return nil, err
		}
		info.UpdatedAt = time.Unix(updated, 0)
		out = append(out, info)
	}
	return out, rows.Err()
}

// Row is a stored message with its database id, which orders the session.
type Row struct {
	ID      int64
	Message fantasy.Message
}

// Rows returns the session's messages with their ids.
func (s *Store) Rows(id string) ([]Row, error) {
	rows, err := s.db.Query(`SELECT id, body FROM messages WHERE session_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		var body string
		if err := rows.Scan(&r.ID, &body); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(body), &r.Message); err != nil {
			return nil, fmt.Errorf("decode message: %w", err)
		}
		r.Message = s.rehydrate(r.Message)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Summary stands in for the messages up to and including ThroughID.
type Summary struct {
	ThroughID int64
	Body      string
}

// AddSummary records that messages up to throughID are summarized as body.
// The messages themselves are kept, so the full transcript stays available.
func (s *Store) AddSummary(id string, throughID int64, body string) error {
	_, err := s.db.Exec(`INSERT INTO summaries (session_id, through_id, body, created_at) VALUES (?, ?, ?, ?)`,
		id, throughID, body, time.Now().Unix())
	return err
}

// LatestSummary returns the newest summary of a session, if there is one.
func (s *Store) LatestSummary(id string) (Summary, bool, error) {
	var sum Summary
	err := s.db.QueryRow(`SELECT through_id, body FROM summaries WHERE session_id = ? ORDER BY id DESC LIMIT 1`, id).
		Scan(&sum.ThroughID, &sum.Body)
	if errors.Is(err, sql.ErrNoRows) {
		return Summary{}, false, nil
	}
	return sum, err == nil, err
}

// SetContextTokens records how large the conversation was at its last request.
func (s *Store) SetContextTokens(id string, tokens int) error {
	_, err := s.db.Exec(`UPDATE sessions SET context_tokens = ? WHERE id = ?`, tokens, id)
	return err
}

// PrunedThrough returns the id of the last message whose tool results are
// replaced by stubs when the session is sent to a model; 0 if none are.
func (s *Store) PrunedThrough(id string) (int64, error) {
	var through int64
	err := s.db.QueryRow(`SELECT pruned_through FROM sessions WHERE id = ?`, id).Scan(&through)
	return through, err
}

// SetPrunedThrough records that tool results in messages up to throughID are
// stubbed. The stored messages are kept, so the transcript stays complete.
func (s *Store) SetPrunedThrough(id string, throughID int64) error {
	_, err := s.db.Exec(`UPDATE sessions SET pruned_through = ? WHERE id = ?`, throughID, id)
	return err
}

var storedImageName = regexp.MustCompile(`^[0-9a-f]{16}\.(png|jpg|gif|webp)$`)

// externalize writes each image in the message to a file named by its content
// and leaves only that name in the stored message.
func (s *Store) externalize(m fantasy.Message) (fantasy.Message, error) {
	var parts []fantasy.MessagePart
	for i, part := range m.Content {
		fp, ok := part.(fantasy.FilePart)
		if !ok || len(fp.Data) == 0 {
			continue
		}
		if parts == nil {
			parts = append([]fantasy.MessagePart(nil), m.Content...)
		}
		sum := sha256.Sum256(fp.Data)
		name := fmt.Sprintf("%x.%s", sum[:8], extensionFor(fp.MediaType))
		path := filepath.Join(s.imagesDir, name)
		if _, err := os.Stat(path); err != nil {
			if err := os.MkdirAll(s.imagesDir, 0o700); err != nil {
				return m, err
			}
			if err := os.WriteFile(path, fp.Data, 0o600); err != nil {
				return m, err
			}
		}
		fp.Data, fp.Filename = nil, name
		parts[i] = fp
	}
	if parts != nil {
		m.Content = parts
	}
	return m, nil
}

// rehydrate reads stored images back in. An image whose file is gone becomes
// a short note so the conversation still loads.
func (s *Store) rehydrate(m fantasy.Message) fantasy.Message {
	var parts []fantasy.MessagePart
	for i, part := range m.Content {
		fp, ok := part.(fantasy.FilePart)
		if !ok || len(fp.Data) > 0 || !storedImageName.MatchString(fp.Filename) {
			continue
		}
		if parts == nil {
			parts = append([]fantasy.MessagePart(nil), m.Content...)
		}
		data, err := os.ReadFile(filepath.Join(s.imagesDir, fp.Filename))
		if err != nil {
			parts[i] = fantasy.TextPart{Text: "[image no longer available]"}
			continue
		}
		fp.Data = data
		parts[i] = fp
	}
	if parts != nil {
		m.Content = parts
	}
	return m
}

func extensionFor(mediaType string) string {
	switch mediaType {
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	}
	return "jpg"
}
