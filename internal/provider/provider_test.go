package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/undeadops/yolo/internal/config"
)

func TestDiscoverModelsSendsKey(t *testing.T) {
	t.Setenv("YOLO_TEST_KEY", "k")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "bad request", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"data":[{"id":"a"},{"id":"b"}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Type: config.TypeOpenAICompat,
		Options: config.Options{BaseURL: srv.URL + "/v1", APIKey: "env:YOLO_TEST_KEY"}}
	ids, err := DiscoverModels(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{"a", "b"}) {
		t.Fatalf("got %v", ids)
	}
}

func TestNewRejectsUnknownType(t *testing.T) {
	if _, err := New(config.Provider{Type: "nope"}); err == nil {
		t.Fatal("expected error")
	}
}
