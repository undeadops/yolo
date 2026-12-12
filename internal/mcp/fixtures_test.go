package mcp

import (
	"time"

	"golang.org/x/oauth2"
)

func oauthConfigFixture() *oauth2.Config {
	return &oauth2.Config{
		ClientID:    "cid",
		RedirectURL: "http://127.0.0.1:1/callback",
		Endpoint:    oauth2.Endpoint{AuthURL: "https://a/authorize", TokenURL: "https://a/token"},
	}
}

func oauthTokenFixture(access, refresh string) *oauth2.Token {
	return &oauth2.Token{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}
}
