package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/undeadops/yolo/internal/config"
)

// ErrNeedsAuth means a server wants an OAuth login that has not happened.
// Background connections report it instead of opening a browser.
var ErrNeedsAuth = errors.New("needs login")

const loginTimeout = 5 * time.Minute

// openURL starts the user's browser. Tests replace it.
var openURL = func(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	}
	return exec.Command("xdg-open", url).Start()
}

// gated lets a handler read saved tokens but refuse to start a new login,
// which would need the user at a browser.
type gated struct {
	auth.OAuthHandler
}

func (gated) Authorize(context.Context, *http.Request, *http.Response) error {
	return ErrNeedsAuth
}

// loopback receives the OAuth redirect on 127.0.0.1.
type loopback struct {
	ln     net.Listener
	srv    *http.Server
	result chan callback
}

type callback struct {
	res auth.AuthorizationResult
	err error
}

func newLoopback() (*loopback, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l := &loopback{ln: ln, result: make(chan callback, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", l.handle)
	l.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go l.srv.Serve(ln)
	return l, nil
}

func (l *loopback) redirectURL() string {
	return fmt.Sprintf("http://%s/callback", l.ln.Addr().String())
}

func (l *loopback) handle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var cb callback
	if e := q.Get("error"); e != "" {
		cb.err = fmt.Errorf("authorization refused: %s %s", e, q.Get("error_description"))
	} else {
		cb.res = auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}
	}
	select {
	case l.result <- cb:
	default:
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if cb.err != nil {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, "<h3>Authorization failed.</h3><p>You can close this tab and check the terminal.</p>")
		return
	}
	io.WriteString(w, "<h3>yolo is authorized.</h3><p>You can close this tab.</p>")
}

func (l *loopback) wait(ctx context.Context) (*auth.AuthorizationResult, error) {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	select {
	case cb := <-l.result:
		if cb.err != nil {
			return nil, cb.err
		}
		return &cb.res, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("timed out waiting for the browser login: %w", ctx.Err())
	}
}

func (l *loopback) close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	l.srv.Shutdown(ctx)
}

// oauthHandler builds the handler for one remote server. With interactive
// false it can use saved tokens but never starts a login. The returned func
// releases the loopback listener.
func oauthHandler(name string, srv config.MCPServer, store *AuthStore, interactive bool, logf func(string, ...any)) (auth.OAuthHandler, func(), error) {
	save := func(cfg *oauth2.Config, tok *oauth2.Token) {
		if store != nil {
			_ = store.Save(name, srv.URL, cfg, tok)
		}
	}
	cfgOAuth := srv.OAuth
	if cfgOAuth == nil {
		cfgOAuth = &config.MCPOAuth{}
	}

	redirect := "http://127.0.0.1/callback" // placeholder: never used without a login
	var lb *loopback
	cleanup := func() {}
	if interactive {
		var err error
		if lb, err = newLoopback(); err != nil {
			return nil, nil, fmt.Errorf("start the login listener: %w", err)
		}
		redirect = lb.redirectURL()
		cleanup = lb.close
	}

	hc := &auth.AuthorizationCodeHandlerConfig{
		RedirectURL:         redirect,
		RequestRefreshToken: true,
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			if lb == nil {
				return nil, ErrNeedsAuth
			}
			logf("Open this URL to log in to %s:\n  %s", name, args.URL)
			if err := openURL(args.URL); err != nil {
				logf("(could not open a browser automatically: %v)", err)
			}
			return lb.wait(ctx)
		},
		NewTokenSource: func(ctx context.Context, cfg *oauth2.Config, tok *oauth2.Token) (oauth2.TokenSource, error) {
			save(cfg, tok)
			return &savingSource{src: cfg.TokenSource(context.Background(), tok), last: tok.AccessToken,
				save: func(t *oauth2.Token) { save(cfg, t) }}, nil
		},
	}
	if cfgOAuth.ClientID != "" {
		hc.PreregisteredClient = &oauthex.ClientCredentials{ClientID: config.ExpandEnv(cfgOAuth.ClientID)}
		if secret := config.ExpandEnv(cfgOAuth.ClientSecret); secret != "" {
			hc.PreregisteredClient.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: secret}
		}
	}
	if cfgOAuth.Scope != "" {
		scopes := strings.Fields(cfgOAuth.Scope)
		hc.ScopeFilter = func([]string) []string { return scopes }
	}
	if hc.PreregisteredClient == nil {
		hc.DynamicClientRegistrationConfig = &auth.DynamicClientRegistrationConfig{
			Metadata: &oauthex.ClientRegistrationMetadata{
				RedirectURIs:            []string{redirect},
				ClientName:              "yolo",
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
			},
		}
	}

	if store != nil {
		if cfg, tok, ok := store.Load(name, srv.URL); ok {
			hc.InitialTokenSource = &savingSource{src: cfg.TokenSource(context.Background(), tok), last: tok.AccessToken,
				save: func(t *oauth2.Token) { save(cfg, t) }}
		}
	}
	h, err := auth.NewAuthorizationCodeHandler(hc)
	if err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("oauth setup: %w", err)
	}
	if !interactive {
		return gated{h}, cleanup, nil
	}
	return h, cleanup, nil
}
