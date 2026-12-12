package engine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/provider"
)

// pngBytes is a real 1x1 PNG, so providers' media sniffing is satisfied.
var pngBytes = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xff\xff?\x00\x05\xfe\x02\xfe\xa7\x9a\xa4\xbc\x00\x00\x00\x00IEND\xaeB`\x82")

func picture() fantasy.FilePart {
	return fantasy.FilePart{Filename: "shot.png", MediaType: "image/png", Data: pngBytes}
}

func okServer(t *testing.T, bodies *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*bodies = append(*bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		chunk(w, `{"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"I see it"},"finish_reason":"stop"}]}`)
		chunk(w, "[DONE]")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestImageIsSentToOpenAICompatibleServers(t *testing.T) {
	var bodies []string
	srv := okServer(t, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "what is this?", Images: []fantasy.FilePart{picture()}}, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodies[0], `"image_url"`) || !strings.Contains(bodies[0], "data:image/png;base64,") {
		t.Fatalf("the image should be sent as an image_url data URI: %.400s", bodies[0])
	}
	msgs, _ := eng.Store.Messages(res.SessionID)
	if fp, ok := msgs[0].Content[1].(fantasy.FilePart); !ok || len(fp.Data) != len(pngBytes) {
		t.Fatalf("the saved message should keep the image: %+v", msgs[0].Content)
	}

	// A follow-up turn replays the image from the session.
	if _, err := eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "and now?"}, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodies[1], "data:image/png;base64,") {
		t.Fatal("the stored image should be replayed on later turns")
	}
}

func TestImageIsSentToAnthropic(t *testing.T) {
	var body string
	claude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "text/event-stream")
		sseEvent(w, "message_start", `{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"model":"c","usage":{"input_tokens":1,"output_tokens":1}}}`)
		sseEvent(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		sseEvent(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"seen"}}`)
		sseEvent(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		sseEvent(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`)
		sseEvent(w, "message_stop", `{"type":"message_stop"}`)
	}))
	defer claude.Close()
	eng := newEngine(t, claude.URL, config.Model{})
	eng.Config.Provider["claude"] = config.Provider{Type: config.TypeAnthropic, Options: config.Options{BaseURL: claude.URL, APIKey: "k"}}

	if _, err := eng.Run(context.Background(), Turn{ModelRef: "claude/c", Prompt: "what is this?", Images: []fantasy.FilePart{picture()}}, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"type":"image"`) || !strings.Contains(body, `"media_type":"image/png"`) || !strings.Contains(body, `"type":"base64"`) {
		t.Fatalf("expected an Anthropic image block: %.500s", body)
	}
}

func seedCatalog(eng *Engine, info provider.ModelInfo) {
	eng.Models = provider.NewCatalog()
	eng.Models.Seed("fake", []provider.ModelInfo{info})
}

func TestTextOnlyModelsRefuseImages(t *testing.T) {
	var bodies []string
	srv := okServer(t, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	seedCatalog(eng, provider.ModelInfo{ID: "m", VisionKnown: true, Vision: false})

	_, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "what is this?", Images: []fantasy.FilePart{picture()}}, Events{})
	if err == nil || !strings.Contains(err.Error(), "does not accept images") || !strings.Contains(err.Error(), "/model") {
		t.Fatalf("err = %v", err)
	}
	if len(bodies) != 0 {
		t.Fatal("nothing should be sent to a model that cannot use the image")
	}
	if infos, _ := eng.Store.List(5); len(infos) != 0 {
		t.Fatal("a refused turn must not create a session")
	}
}

func TestEarlierImagesAreDroppedForTextOnlyModels(t *testing.T) {
	var bodies []string
	srv := okServer(t, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	seedCatalog(eng, provider.ModelInfo{ID: "m", VisionKnown: true, Vision: true})
	res, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "look", Images: []fantasy.FilePart{picture()}}, Events{})
	if err != nil {
		t.Fatal(err)
	}

	seedCatalog(eng, provider.ModelInfo{ID: "m", VisionKnown: true, Vision: false}) // the user switched to a text-only model
	if _, err := eng.Run(context.Background(), Turn{SessionID: res.SessionID, ModelRef: "fake/m", Prompt: "continue"}, Events{}); err != nil {
		t.Fatalf("a text turn on a session with an old image must work: %v", err)
	}
	if strings.Contains(bodies[1], "base64") || !strings.Contains(bodies[1], "image omitted") {
		t.Fatalf("the image should be replaced by a note: %.400s", bodies[1])
	}
	if msgs, _ := eng.Store.Messages(res.SessionID); len(msgs[0].Content) != 2 {
		t.Fatal("the stored message must keep its image")
	} else if _, ok := msgs[0].Content[1].(fantasy.FilePart); !ok {
		t.Fatal("the stored image must stay an image")
	}
}

func TestVisionDetection(t *testing.T) {
	var bodies []string
	srv := okServer(t, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	eng.Config.Provider["claude"] = config.Provider{Type: config.TypeAnthropic}
	yes := true
	no := false
	eng.Config.Provider["fake"] = config.Provider{
		Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL},
		Models: map[string]config.Model{"forced": {Vision: &yes}, "blocked": {Vision: &no}},
	}
	seedCatalog(eng, provider.ModelInfo{ID: "reported", VisionKnown: true, Vision: true})
	eng.Models.Seed("fake", []provider.ModelInfo{
		{ID: "reported", VisionKnown: true, Vision: true},
		{ID: "textonly", VisionKnown: true},
		{ID: "silent"},
		{ID: "blocked", VisionKnown: true, Vision: true},
	})

	for ref, want := range map[string][2]bool{
		"claude/anything": {true, true},
		"fake/reported":   {true, true},
		"fake/textonly":   {false, true},
		"fake/silent":     {false, false}, // the server did not say
		"fake/forced":     {true, true},   // the config says so
		"fake/blocked":    {false, true},  // the config beats the server
		"nonsense":        {false, false},
		"nosuch/model":    {false, false},
	} {
		if v, known := eng.Vision(ref); v != want[0] || known != want[1] {
			t.Errorf("Vision(%q) = %v,%v want %v,%v", ref, v, known, want[0], want[1])
		}
	}
}

func TestUnknownVisionIsAllowedThrough(t *testing.T) {
	var bodies []string
	srv := okServer(t, &bodies)
	eng := newEngine(t, srv.URL, config.Model{})
	seedCatalog(eng, provider.ModelInfo{ID: "m"}) // the server never said
	if _, err := eng.Run(context.Background(), Turn{ModelRef: "fake/m", Prompt: "try it", Images: []fantasy.FilePart{picture()}}, Events{}); err != nil {
		t.Fatalf("with no information the image should be tried: %v", err)
	}
	if len(bodies) != 1 {
		t.Fatalf("requests = %d", len(bodies))
	}
}
