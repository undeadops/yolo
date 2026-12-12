package mcp

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/oauth2"
)

// savedAuth is what we keep per server so later runs can refresh without a
// browser: the OAuth client the server registered for us and its tokens.
type savedAuth struct {
	ServerURL string         `json:"server_url"`
	Config    *oauth2.Config `json:"config"`
	Token     *oauth2.Token  `json:"token"`
}

// AuthStore keeps OAuth tokens for MCP servers in a 0600 JSON file.
type AuthStore struct {
	path string
	mu   sync.Mutex
}

func NewAuthStore(path string) *AuthStore { return &AuthStore{path: path} }

// DefaultAuthPath is $XDG_DATA_HOME/yolo/mcp-auth.json, next to the session
// database.
func DefaultAuthPath() (string, error) {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "yolo", "mcp-auth.json"), nil
}

func (s *AuthStore) readAll() (map[string]savedAuth, error) {
	all := map[string]savedAuth{}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	return all, nil
}

func (s *AuthStore) writeAll(all map[string]savedAuth) error {
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Load returns the saved login for a server, if it was made against the same URL.
func (s *AuthStore) Load(name, serverURL string) (*oauth2.Config, *oauth2.Token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readAll()
	if err != nil {
		return nil, nil, false
	}
	saved, ok := all[name]
	if !ok || saved.ServerURL != serverURL || saved.Config == nil || saved.Token == nil {
		return nil, nil, false
	}
	return saved.Config, saved.Token, true
}

func (s *AuthStore) Save(name, serverURL string, cfg *oauth2.Config, tok *oauth2.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readAll()
	if err != nil {
		all = map[string]savedAuth{}
	}
	all[name] = savedAuth{ServerURL: serverURL, Config: cfg, Token: tok}
	return s.writeAll(all)
}

// Delete forgets a server's login and reports whether there was one.
func (s *AuthStore) Delete(name string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readAll()
	if err != nil {
		return false, err
	}
	if _, ok := all[name]; !ok {
		return false, nil
	}
	delete(all, name)
	return true, s.writeAll(all)
}

// savingSource wraps a token source and stores the token whenever it changes,
// so a refreshed token survives the process.
type savingSource struct {
	src  oauth2.TokenSource
	save func(*oauth2.Token)

	mu   sync.Mutex
	last string
}

func (s *savingSource) Token() (*oauth2.Token, error) {
	tok, err := s.src.Token()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	changed := tok.AccessToken != s.last
	s.last = tok.AccessToken
	s.mu.Unlock()
	if changed {
		s.save(tok)
	}
	return tok, nil
}
