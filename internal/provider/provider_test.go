package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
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
	if _, err := New(config.Provider{Type: "nope"}, nil); err == nil {
		t.Fatal("expected error")
	}
}

func modelsServer(t *testing.T, body string, hits *atomic.Int32) config.Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL + "/v1"}}
}

func TestDiscoverModelInfoUnderstandsServerFlavors(t *testing.T) {
	p := modelsServer(t, `{"data":[
		{"id":"omlx-llm","model_type":"llm","max_model_len":262144},
		{"id":"omlx-vlm","model_type":"vlm","max_model_len":128000},
		{"id":"lmstudio","type":"vlm","max_context_length":32768},
		{"id":"openrouter","context_length":200000,"architecture":{"input_modalities":["text","image"]}},
		{"id":"caps","context_window":8192,"capabilities":["completion","vision"]},
		{"id":"bare"}
	]}`, nil)
	infos, err := DiscoverModelInfo(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]ModelInfo{
		"omlx-llm":   {ID: "omlx-llm", ContextTokens: 262144, VisionKnown: true},
		"omlx-vlm":   {ID: "omlx-vlm", ContextTokens: 128000, Vision: true, VisionKnown: true},
		"lmstudio":   {ID: "lmstudio", ContextTokens: 32768, Vision: true, VisionKnown: true},
		"openrouter": {ID: "openrouter", ContextTokens: 200000, Vision: true, VisionKnown: true},
		"caps":       {ID: "caps", ContextTokens: 8192, Vision: true, VisionKnown: true},
		"bare":       {ID: "bare"},
	}
	if len(infos) != len(want) {
		t.Fatalf("got %d infos", len(infos))
	}
	for _, got := range infos {
		if got != want[got.ID] {
			t.Errorf("%s: got %+v want %+v", got.ID, got, want[got.ID])
		}
	}
}

func TestCatalogFetchesOnceAndNotifies(t *testing.T) {
	var hits atomic.Int32
	p := modelsServer(t, `{"data":[{"id":"m","max_model_len":4096,"model_type":"vlm"}]}`, &hits)
	c := NewCatalog()
	var updates atomic.Int32
	c.SetOnUpdate(func() { updates.Add(1) })

	if _, ok := c.Info("p", "m"); ok {
		t.Fatal("nothing is known before the first refresh")
	}
	c.Refresh(context.Background(), "p", p)
	info, ok := c.Info("p", "m")
	if !ok || info.ContextTokens != 4096 || !info.Vision {
		t.Fatalf("info = %+v %v", info, ok)
	}
	c.Refresh(context.Background(), "p", p) // inside the retry window: no second request
	if hits.Load() != 1 || updates.Load() != 1 {
		t.Fatalf("requests=%d updates=%d", hits.Load(), updates.Load())
	}
	if _, ok := c.Info("p", "other"); ok {
		t.Fatal("unknown model")
	}
}

func TestCatalogFailureIsQuietAndNotRetriedAtOnce(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	p := config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	c := NewCatalog()
	var updates atomic.Int32
	c.SetOnUpdate(func() { updates.Add(1) })
	c.Refresh(context.Background(), "p", p)
	c.Refresh(context.Background(), "p", p)
	if hits.Load() != 1 || updates.Load() != 0 {
		t.Fatalf("requests=%d updates=%d", hits.Load(), updates.Load())
	}
}

func TestCatalogIgnoresAnthropicProviders(t *testing.T) {
	c := NewCatalog()
	c.Refresh(context.Background(), "claude", config.Provider{Type: config.TypeAnthropic})
	if _, ok := c.Info("claude", "x"); ok {
		t.Fatal("anthropic has no /models listing to read")
	}
}

func TestSetOnUpdateIsSafeWhileLookupsRun(t *testing.T) {
	p := modelsServer(t, `{"data":[{"id":"m"}]}`, nil)
	c := NewCatalog()
	var updates atomic.Int32
	done := make(chan struct{})
	go func() { c.Refresh(context.Background(), "p", p); close(done) }()
	c.SetOnUpdate(func() { updates.Add(1) }) // set while the lookup is in flight
	<-done
	if _, ok := c.Info("p", "m"); !ok {
		t.Fatal("the lookup should have finished")
	}
}
