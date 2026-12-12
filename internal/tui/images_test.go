package tui

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/clipboard"
	"github.com/undeadops/yolo/internal/config"
	"github.com/undeadops/yolo/internal/imageprep"
	"github.com/undeadops/yolo/internal/provider"
)

func writePNG(t *testing.T, dir, name string) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		img.Pix[i] = uint8(i * 7)
	}
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// vlmModel returns a model wired to a server that records chat bodies, with
// the catalog saying whether "m" can see images.
func vlmModel(t *testing.T, vision bool) (*Model, *[]string) {
	t.Helper()
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprint(w, `{"data":[{"id":"b-model"},{"id":"a-model"}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"I see it"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	m, _ := newModel(t)
	m.eng.Config.Provider["fake"] = config.Provider{Type: config.TypeOpenAICompat, Options: config.Options{BaseURL: srv.URL}}
	m.eng.Models = provider.NewCatalog()
	m.eng.Models.Seed("fake", []provider.ModelInfo{{ID: "m", VisionKnown: true, Vision: vision}})
	m.resolveVision() // as when the model was selected, now that the server's answer is known
	return m, &bodies
}

// deliver runs a command and feeds what it produced back to the model.
func deliver(m *Model, cmd tea.Cmd) {
	for _, msg := range runCmd(cmd) {
		m.Update(msg)
	}
}

func TestPastedImagePathBecomesAChip(t *testing.T) {
	dir := t.TempDir()
	plainPath := writePNG(t, dir, "shot.png")
	spaced := writePNG(t, dir, "Screen Shot 1.png")
	home := t.TempDir()
	writePNG(t, home, "in-home.png")

	for name, pasted := range map[string]string{
		"plain":   plainPath,
		"quoted":  `'` + plainPath + `'`,
		"dquoted": `"` + plainPath + `"`,
		"file://": "file://" + plainPath,
		"spaces":  strings.ReplaceAll(spaced, " ", `\ `),
		"tilde":   "~/in-home.png",
		"padded":  "  " + plainPath + "\n",
	} {
		m, _ := vlmModel(t, true)
		t.Setenv("HOME", home) // after the helper, which gives each model its own HOME
		_, cmd := m.Update(tea.PasteMsg{Content: pasted})
		if cmd == nil {
			t.Fatalf("%s: a pasted image path should start loading the image", name)
		}
		deliver(m, cmd)
		if got := m.input.Value(); got != "[Image #1]" {
			t.Errorf("%s: input = %q", name, got)
		}
		if len(m.images.items) != 1 {
			t.Errorf("%s: images = %d", name, len(m.images.items))
		}
	}
}

func TestSeveralDroppedFilesAttachSeveralImages(t *testing.T) {
	dir := t.TempDir()
	a, b := writePNG(t, dir, "a.png"), writePNG(t, dir, "b.png")
	m, _ := vlmModel(t, true)
	_, cmd := m.Update(tea.PasteMsg{Content: a + "\n" + b})
	deliver(m, cmd)
	if len(m.images.items) != 2 || strings.Count(m.input.Value(), "[Image #") != 2 {
		t.Fatalf("input = %q images = %d", m.input.Value(), len(m.images.items))
	}
}

func TestNonImagePastesStayText(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes.txt")
	os.WriteFile(notes, []byte("x"), 0o644)
	png := writePNG(t, dir, "a.png")
	for name, pasted := range map[string]string{
		"text file":     notes,
		"missing image": filepath.Join(dir, "gone.png"),
		"prose":         "please look at " + png,
		"mixed":         png + "\nand some words",
		"relative":      "a.png",
	} {
		m, _ := vlmModel(t, true)
		_, cmd := m.Update(tea.PasteMsg{Content: pasted})
		if cmd != nil {
			t.Errorf("%s should paste as text", name)
		}
		if m.input.Value() != pasted {
			t.Errorf("%s: input = %q", name, m.input.Value())
		}
	}
}

func TestClipboardWithoutAnImageExplainsItself(t *testing.T) {
	m, _ := vlmModel(t, true)
	m.Update(imageReady{err: clipboard.ErrNoImage})
	if got := lastNotice(t, m); !strings.Contains(got, "no image on the clipboard") {
		t.Fatalf("notice = %q", got)
	}
	m.Update(imageReady{err: fmt.Errorf("osascript failed")})
	if last := m.blocks[len(m.blocks)-1]; last.kind != blockError || !strings.Contains(last.text, "osascript failed") {
		t.Fatalf("last = %+v", last)
	}
	if len(m.images.items) != 0 || m.input.Value() != "" {
		t.Fatal("nothing should attach")
	}
	if _, cmd := m.Update(tea.KeyPressMsg(tea.Key{Code: 'v', Mod: tea.ModCtrl})); cmd == nil {
		t.Fatal("ctrl+v should read the clipboard")
	}
}

func TestTextOnlyModelRefusesToAttach(t *testing.T) {
	m, _ := vlmModel(t, false)
	m.Update(imageReady{img: imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("x")}})
	if got := lastNotice(t, m); !strings.Contains(got, "cannot see images") || !strings.Contains(got, "/model") {
		t.Fatalf("notice = %q", got)
	}
	if m.input.Value() != "" {
		t.Fatal("no chip for a model that cannot use it")
	}
}

func TestImageIsSentWithTheMessage(t *testing.T) {
	m, bodies := vlmModel(t, true)
	var got []tea.Msg
	m.send = func(msg tea.Msg) { got = append(got, msg) }
	typeText(m, "what is wrong here? ")
	m.Update(imageReady{img: imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("\x89PNG-fake")}})
	if !strings.HasSuffix(m.input.Value(), "[Image #1]") {
		t.Fatalf("input = %q", m.input.Value())
	}

	_, cmd := m.Update(press("enter"))
	for _, msg := range append(got, runCmd(cmd)...) {
		m.Update(msg)
	}
	if len(*bodies) != 1 || !strings.Contains((*bodies)[0], "image_url") || !strings.Contains((*bodies)[0], "data:image/png;base64,") {
		t.Fatalf("the image must reach the model: %.300v", *bodies)
	}
	if m.blocks[0].text != "what is wrong here? [Image #1]" {
		t.Fatalf("transcript = %q", m.blocks[0].text)
	}
	if len(m.images.items) != 0 {
		t.Fatal("attachments are cleared after sending")
	}
}

func TestDeletingAChipDropsItsImage(t *testing.T) {
	m, bodies := vlmModel(t, true)
	var got []tea.Msg
	m.send = func(msg tea.Msg) { got = append(got, msg) }
	m.Update(imageReady{img: imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("\x89PNG-fake")}})
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyBackspace})) // removes the whole chip
	if m.input.Value() != "" {
		t.Fatalf("input = %q", m.input.Value())
	}
	typeText(m, "never mind")
	_, cmd := m.Update(press("enter"))
	for _, msg := range append(got, runCmd(cmd)...) {
		m.Update(msg)
	}
	if strings.Contains((*bodies)[0], "image_url") {
		t.Fatal("an image whose chip was deleted must not be sent")
	}
}

func TestSendRefusedAfterSwitchingToATextOnlyModel(t *testing.T) {
	m, bodies := vlmModel(t, true)
	m.eng.Models.Seed("fake", []provider.ModelInfo{
		{ID: "m", VisionKnown: true, Vision: true},
		{ID: "plain", VisionKnown: true, Vision: false},
	})
	m.Update(imageReady{img: imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("x")}})
	typeText(m, "hi ")
	m.command("/model fake/plain") // selecting a model resolves its vision support

	_, cmd := m.Update(press("enter"))
	if cmd != nil || m.busy() {
		t.Fatal("must not send")
	}
	if got := lastNotice(t, m); !strings.Contains(got, "still in the box") {
		t.Fatalf("notice = %q", got)
	}
	if !strings.Contains(m.input.Value(), "[Image #1]") || len(*bodies) != 0 {
		t.Fatal("the message and its image should be kept")
	}
}

func TestImageLimitPerMessage(t *testing.T) {
	m, _ := vlmModel(t, true)
	img := imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("x")}
	for i := 0; i < maxImagesPerMessage+2; i++ {
		m.Update(imageReady{img: img})
	}
	if n := strings.Count(m.input.Value(), "[Image #"); n != maxImagesPerMessage {
		t.Fatalf("chips = %d", n)
	}
	if got := lastNotice(t, m); !strings.Contains(got, "at most") {
		t.Fatalf("notice = %q", got)
	}
}

func TestImageCommand(t *testing.T) {
	dir := t.TempDir()
	path := writePNG(t, dir, "x.png")
	m, _ := vlmModel(t, true)
	if cmd := m.command("/image"); cmd != nil || !strings.Contains(lastNotice(t, m), "usage: /image PATH") {
		t.Fatal("usage hint expected")
	}
	if cmd := m.command("/image " + filepath.Join(dir, "gone.png")); cmd != nil || !strings.Contains(lastNotice(t, m), "not an image file") {
		t.Fatal("a missing file should be explained")
	}
	cmd := m.command("/image " + path)
	if cmd == nil {
		t.Fatal("a real image should load")
	}
	deliver(m, cmd)
	if m.input.Value() != "[Image #1]" {
		t.Fatalf("input = %q", m.input.Value())
	}
}

func TestResumedSessionShowsImageNotes(t *testing.T) {
	blocks := fromMessages([]fantasy.Message{
		fantasy.NewUserMessage("look", fantasy.FilePart{MediaType: "image/png", Data: []byte("x")}),
	})
	if len(blocks) != 2 || blocks[1].kind != blockNotice || !strings.Contains(blocks[1].text, "image attached") {
		t.Fatalf("blocks = %+v", blocks)
	}
}

func TestChipsOrderFollowsTheText(t *testing.T) {
	var a attachments
	one := a.add(imageprep.Image{Name: "one"})
	two := a.add(imageprep.Image{Name: "two"})
	got := a.referenced("see " + two + " then " + one + " and " + two + " again, plus [Image #9]")
	if len(got) != 2 || got[0].Name != "two" || got[1].Name != "one" {
		t.Fatalf("got %+v", got)
	}
}

func TestVisionIsResolvedWhenAModelIsSelectedAndRemembered(t *testing.T) {
	m, _ := vlmModel(t, true)
	if !m.vision.known || !m.vision.supported {
		t.Fatalf("the starting model should be resolved: %+v", m.vision)
	}

	// The server's answer changes, but the selected model's state is
	// remembered until another model is selected.
	m.eng.Models.Seed("fake", []provider.ModelInfo{
		{ID: "m", VisionKnown: true, Vision: false},
		{ID: "other", VisionKnown: true, Vision: false},
		{ID: "eyes", VisionKnown: true, Vision: true},
	})
	img := imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("x")}
	m.Update(imageReady{img: img})
	if m.input.Value() != "[Image #1]" {
		t.Fatalf("a remembered 'can see' state should still attach, input = %q", m.input.Value())
	}

	m.command("/model fake/other")
	if !m.vision.known || m.vision.supported {
		t.Fatalf("selecting a model resolves it again: %+v", m.vision)
	}
	m.input.Reset()
	m.Update(imageReady{img: img})
	if m.input.Value() != "" || !strings.Contains(lastNotice(t, m), "cannot see images") {
		t.Fatal("a text-only selection must refuse")
	}

	m.command("/model fake/eyes")
	if !m.vision.supported {
		t.Fatalf("state = %+v", m.vision)
	}
}

func TestPickerSelectionAndResumeResolveVision(t *testing.T) {
	m, _ := vlmModel(t, true)
	m.eng.Models.Seed("fake", []provider.ModelInfo{
		{ID: "m", VisionKnown: true, Vision: true},
		{ID: "a-model", VisionKnown: true, Vision: false},
		{ID: "b-model", VisionKnown: true, Vision: true},
	})
	openPicker(t, m, "")
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	m.Update(press("enter")) // the picker lists b-model, then a-model
	if m.modelRef != "fake/a-model" || !m.vision.known || m.vision.supported {
		t.Fatalf("picker selection: %s %+v", m.modelRef, m.vision)
	}

	id, _ := m.eng.Store.Create("fake/b-model", m.eng.Workspace.Root, "earlier")
	m.command("/resume " + id)
	if m.modelRef != "fake/b-model" || !m.vision.supported {
		t.Fatalf("resume should resolve the session's model: %s %+v", m.modelRef, m.vision)
	}
}

func TestUnknownVisionResolvesWhenTheServerAnswers(t *testing.T) {
	m, _ := vlmModel(t, true)
	m.eng.Models = provider.NewCatalog() // the server has not answered yet
	m.eng.Models.Seed("fake", []provider.ModelInfo{{ID: "m"}})
	m.resolveVision()
	if m.vision.known {
		t.Fatal("nothing is known yet")
	}
	img := imageprep.Image{Name: "a.png", MediaType: "image/png", Data: []byte("x")}
	m.Update(imageReady{img: img})
	if m.input.Value() != "[Image #1]" {
		t.Fatal("unknown means the image is tried")
	}

	m.eng.Models.Seed("fake", []provider.ModelInfo{{ID: "m", VisionKnown: true, Vision: false}})
	m.Update(infoMsg{}) // what the catalog's update callback sends
	if !m.vision.known || m.vision.supported {
		t.Fatalf("the late answer should be picked up: %+v", m.vision)
	}
	m.Update(infoMsg{}) // once known it is remembered, not re-asked
	m.eng.Models.Seed("fake", []provider.ModelInfo{{ID: "m", VisionKnown: true, Vision: true}})
	m.Update(infoMsg{})
	if m.vision.supported {
		t.Fatal("a known answer stays until another model is selected")
	}
}

func TestPromptBoxShowsVisionSupport(t *testing.T) {
	m, _ := vlmModel(t, true)
	if got := plain(m.promptBox(100)); !strings.Contains(got, "vision") || strings.Contains(got, "text only") {
		t.Fatalf("prompt = %q", got)
	}
	m.vision = visionState{known: true}
	if got := plain(m.promptBox(100)); !strings.Contains(got, "text only") {
		t.Fatalf("prompt = %q", got)
	}
	m.vision = visionState{}
	if got := plain(m.promptBox(100)); strings.Contains(got, "vision") || strings.Contains(got, "text only") {
		t.Fatalf("unknown should say nothing: %q", got)
	}
}

func TestInitAsksForOneRefreshSoEarlyAnswersAreNotLost(t *testing.T) {
	m, _ := vlmModel(t, true)
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init should return commands")
	}
	var sawInfo bool
	for _, msg := range runBatch(cmd) {
		if _, ok := msg.(infoMsg); ok {
			sawInfo = true
		}
	}
	if !sawInfo {
		t.Fatal("Init must send an infoMsg")
	}
}

// runBatch runs a command and everything it batches, skipping the blinking cursor.
func runBatch(cmd tea.Cmd) []tea.Msg {
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range msg {
			if c != nil {
				out = append(out, runBatch(c)...)
			}
		}
		return out
	case nil:
		return nil
	default:
		return []tea.Msg{msg}
	}
}
