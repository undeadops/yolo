package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/undeadops/yolo/internal/config"
)

const omlxStatus = `{"final_ceiling":42425419556,"load_seconds_per_gb_estimate":0.3376557342883387,"models":[
 {"id":"big","loaded":false,"is_loading":false,"estimated_size":21586684521},
 {"id":"warm","loaded":true,"is_loading":false,"estimated_size":10000000000,"last_access":1797703271.2},
 {"id":"busy","loaded":false,"is_loading":true,"estimated_size":4000000000},
 {"id":"hot","loaded":true,"is_loading":false,"estimated_size":9000000000,"last_access":1797755271.9}]}`

func statusServer(t *testing.T, key string) config.Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models/status" {
			http.NotFound(w, r)
			return
		}
		if key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(omlxStatus))
	}))
	t.Cleanup(srv.Close)
	return config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL + "/v1", APIKey: key}}
}

func TestLoadStatusEstimatesFromSizeAndMeasuredLoadSpeed(t *testing.T) {
	p := statusServer(t, "secret")
	info, err := LoadStatus(context.Background(), p, "big")
	if err != nil {
		t.Fatal(err)
	}
	if info.Loaded || info.Loading || info.SizeGB < 21.5 || info.SizeGB > 21.7 {
		t.Fatalf("info = %+v", info)
	}
	if got := info.Estimate.Round(time.Second); got != 7*time.Second { // 21.6 GB at 0.34 s/GB
		t.Fatalf("estimate = %v", got)
	}
	if got := info.Hint("big"); got != "the server is loading big (21.6 GB, load takes about 7s, then it reads the prompt)" {
		t.Fatalf("hint = %q", got)
	}

	warm, _ := LoadStatus(context.Background(), p, "warm")
	if !warm.Loaded || warm.Hint("warm") != "the model is loaded, so this is the server reading the prompt" {
		t.Fatalf("a loaded model: %+v / %q", warm, warm.Hint("warm"))
	}
	busy, _ := LoadStatus(context.Background(), p, "busy")
	if !busy.Loading || busy.Hint("busy") != "the server is loading busy (4.0 GB, load takes about 1s, then it reads the prompt)" {
		t.Fatalf("a model mid-load: %+v / %q", busy, busy.Hint("busy"))
	}
}

func TestLoadedModelsPicksTheOnesInMemoryMostRecentlyUsedFirst(t *testing.T) {
	p := statusServer(t, "")
	ids, err := LoadedModels(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	want := "hot" // most recently used; the server's list order differs
	if len(ids) != 2 || ids[0] != want || ids[1] != "warm" {
		t.Fatalf("loaded = %v, want [%s warm]", ids, want)
	}
	id, ok := LoadedModel(context.Background(), p)
	if !ok || id != want {
		t.Fatalf("LoadedModel() = %q, ok %v", id, ok)
	}

	p2 := statusServer(t, "") // a server without the endpoint answers with no hint either way
	p2.Options.BaseURL += "/nope"
	if _, err := LoadedModels(context.Background(), p2); err == nil {
		t.Fatal("want an error for a server without /models/status")
	}
	id, ok = LoadedModel(context.Background(), p2)
	if ok || id != "" {
		t.Fatalf("LoadedModel() = %q, ok %v; want no model", id, ok)
	}
}

func TestLoadedModelReportsNothingWhenEveryModelIsCold(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"load_seconds_per_gb_estimate":1,"models":[{"id":"cold","loaded":false}]}`))
	}))
	defer srv.Close()
	p := config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL + "/v1"}}
	if id, ok := LoadedModel(context.Background(), p); ok || id != "" {
		t.Fatalf("LoadedModel() = %q, ok %v; want nothing loaded", id, ok)
	}
}

func TestLoadStatusFailsQuietlyWhereTheEndpointIsMissing(t *testing.T) {
	p := statusServer(t, "")
	p.Options.BaseURL += "/nope"
	if _, err := LoadStatus(context.Background(), p, "big"); err == nil {
		t.Fatal("a 404 is an error the caller turns into no hint")
	}
	p = statusServer(t, "right")
	p.Options.APIKey = "wrong"
	if _, err := LoadStatus(context.Background(), p, "big"); err == nil {
		t.Fatal("a rejected key is an error")
	}
	p = statusServer(t, "")
	if _, err := LoadStatus(context.Background(), p, "unknown-model"); err == nil {
		t.Fatal("a model the server does not list has no status")
	}
	if got := (LoadInfo{}).Hint("m"); got != "the server is loading m" {
		t.Fatalf("with nothing known: %q", got)
	}
}
