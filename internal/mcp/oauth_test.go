package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/tools"
)

// mockOAuth is an MCP server behind an OAuth authorization server, all on one
// httptest server: protected-resource metadata, authorization-server
// metadata, dynamic registration, authorize, and token endpoints.
type mockOAuth struct {
	ts *httptest.Server

	registrations atomic.Int32
	codeGrants    atomic.Int32
	refreshGrants atomic.Int32
	deny          atomic.Bool

	mu           sync.Mutex
	lastClientID string
}

func newMockOAuth(t *testing.T) *mockOAuth {
	t.Helper()
	m := &mockOAuth{}
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return newFakeServer("oauth: ") }, nil)
	mux := http.NewServeMux()
	var base string

	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"resource":              base + "/mcp",
			"authorization_servers": []string{base},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                base,
			"authorization_endpoint":                base + "/authorize",
			"token_endpoint":                        base + "/token",
			"registration_endpoint":                 base + "/register",
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		m.registrations.Add(1)
		var meta map[string]any
		json.NewDecoder(r.Body).Decode(&meta)
		meta["client_id"] = fmt.Sprintf("client-%d", m.registrations.Load())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(meta)
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		m.mu.Lock()
		m.lastClientID = q.Get("client_id")
		m.mu.Unlock()
		if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "PKCE required", http.StatusBadRequest)
			return
		}
		target, _ := url.Parse(q.Get("redirect_uri"))
		v := target.Query()
		if m.deny.Load() {
			v.Set("error", "access_denied")
		} else {
			v.Set("code", "the-code")
		}
		v.Set("state", q.Get("state"))
		target.RawQuery = v.Encode()
		http.Redirect(w, r, target.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "the-code" || r.Form.Get("code_verifier") == "" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			m.codeGrants.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-1", "token_type": "Bearer", "refresh_token": "ref-1", "expires_in": 3600})
		case "refresh_token":
			if r.Form.Get("refresh_token") != "ref-1" {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			m.refreshGrants.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-2", "token_type": "Bearer", "refresh_token": "ref-1", "expires_in": 3600})
		default:
			http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer tok-1", "Bearer tok-2":
			mcpHandler.ServeHTTP(w, r)
		default:
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, base))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	})
	m.ts = httptest.NewServer(mux)
	base = m.ts.URL
	t.Cleanup(m.ts.Close)
	return m
}

func (m *mockOAuth) server() config.MCPServer {
	return config.MCPServer{Type: config.MCPRemote, URL: m.ts.URL + "/mcp", Transport: "http", Trust: true}
}

// browser stands in for the user's browser: it follows the authorization URL,
// which redirects to yolo's loopback listener.
func browser(t *testing.T) *atomic.Int32 {
	t.Helper()
	var opened atomic.Int32
	old := openURL
	openURL = func(u string) error {
		opened.Add(1)
		go func() {
			if resp, err := http.Get(u); err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	t.Cleanup(func() { openURL = old })
	return &opened
}

func connectOne(t *testing.T, srv config.MCPServer, store *AuthStore, interactive bool) (*Manager, Status) {
	t.Helper()
	var logs []string
	mgr := NewManager(map[string]config.MCPServer{"prot": srv}, store, Options{
		Interactive: interactive,
		Logf:        func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	t.Cleanup(mgr.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mgr.Start(ctx)
	mgr.Wait(ctx)
	return mgr, mgr.Status()[0]
}

func TestOAuthLoginSavesTokensAndLaterRunsNeedNoBrowser(t *testing.T) {
	mock := newMockOAuth(t)
	opened := browser(t)
	store := NewAuthStore(filepath.Join(t.TempDir(), "auth.json"))

	// 1. Interactive login: discovery, dynamic registration, browser, token.
	mgr, st := connectOne(t, mock.server(), store, true)
	if st.State != StateConnected || st.Tools != 3 {
		t.Fatalf("login failed: %+v", st)
	}
	if mock.registrations.Load() != 1 || mock.codeGrants.Load() != 1 || opened.Load() != 1 {
		t.Fatalf("registrations=%d codeGrants=%d browsers=%d", mock.registrations.Load(), mock.codeGrants.Load(), opened.Load())
	}
	resp := call(t, byName(mgr.Tools(nil, &tools.Workspace{Root: t.TempDir()}))["prot_echo"], `{"text":"x"}`)
	if resp.IsError || resp.Content != "oauth: x" {
		t.Fatalf("call through OAuth failed: %+v", resp)
	}
	cfg, tok, ok := store.Load("prot", mock.server().URL)
	if !ok || tok.AccessToken != "tok-1" || tok.RefreshToken != "ref-1" || cfg.ClientID != "client-1" {
		t.Fatalf("saved login = %+v %+v %v", cfg, tok, ok)
	}
	mgr.Close()

	// 2. A later, non-interactive run reuses the saved token: no new browser,
	// registration or token exchange.
	_, st = connectOne(t, mock.server(), store, false)
	if st.State != StateConnected || mock.registrations.Load() != 1 || mock.codeGrants.Load() != 1 || opened.Load() != 1 {
		t.Fatalf("saved login not reused: %+v regs=%d grants=%d browsers=%d", st, mock.registrations.Load(), mock.codeGrants.Load(), opened.Load())
	}

	// 3. An expired access token is refreshed and the new one is saved.
	expired := *tok
	expired.AccessToken = "stale"
	expired.Expiry = time.Now().Add(-time.Hour)
	if err := store.Save("prot", mock.server().URL, cfg, &expired); err != nil {
		t.Fatal(err)
	}
	_, st = connectOne(t, mock.server(), store, false)
	if st.State != StateConnected || mock.refreshGrants.Load() != 1 || opened.Load() != 1 {
		t.Fatalf("refresh failed: %+v refreshes=%d browsers=%d", st, mock.refreshGrants.Load(), opened.Load())
	}
	if _, tok, _ := store.Load("prot", mock.server().URL); tok.AccessToken != "tok-2" {
		t.Fatalf("refreshed token not saved: %+v", tok)
	}
}

func TestBackgroundConnectNeedsLoginInsteadOfOpeningBrowser(t *testing.T) {
	mock := newMockOAuth(t)
	opened := browser(t)
	store := NewAuthStore(filepath.Join(t.TempDir(), "auth.json"))

	_, st := connectOne(t, mock.server(), store, false)
	if st.State != StateNeedsAuth {
		t.Fatalf("status = %+v", st)
	}
	if opened.Load() != 0 || mock.registrations.Load() != 0 {
		t.Fatalf("background mode must not open a browser (%d) or register a client (%d)", opened.Load(), mock.registrations.Load())
	}
	if !strings.Contains(st.Summary(), "yolo mcp auth prot") {
		t.Fatalf("summary should say how to log in: %q", st.Summary())
	}
}

func TestOAuthRefusedInBrowserFails(t *testing.T) {
	mock := newMockOAuth(t)
	mock.deny.Store(true)
	browser(t)
	store := NewAuthStore(filepath.Join(t.TempDir(), "auth.json"))

	_, st := connectOne(t, mock.server(), store, true)
	if st.State != StateFailed || !strings.Contains(st.Err, "access_denied") {
		t.Fatalf("status = %+v", st)
	}
	if _, _, ok := store.Load("prot", mock.server().URL); ok {
		t.Fatal("nothing should be saved after a refusal")
	}
}

func TestPreregisteredClientSkipsRegistration(t *testing.T) {
	mock := newMockOAuth(t)
	browser(t)
	srv := mock.server()
	srv.OAuth = &config.MCPOAuth{ClientID: "my-client", Scope: "read"}
	store := NewAuthStore(filepath.Join(t.TempDir(), "auth.json"))

	_, st := connectOne(t, srv, store, true)
	if st.State != StateConnected {
		t.Fatalf("status = %+v", st)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.registrations.Load() != 0 || mock.lastClientID != "my-client" {
		t.Fatalf("registrations=%d clientID=%q", mock.registrations.Load(), mock.lastClientID)
	}
}

func TestOAuthDisabledNeverLogsIn(t *testing.T) {
	mock := newMockOAuth(t)
	opened := browser(t)
	srv := mock.server()
	srv.OAuth = &config.MCPOAuth{Disabled: true}
	_, st := connectOne(t, srv, nil, true)
	if st.State != StateFailed || opened.Load() != 0 {
		t.Fatalf("status = %+v browsers=%d", st, opened.Load())
	}
}
