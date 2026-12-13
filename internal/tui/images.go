package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/fantasy"

	"github.com/undeadops/yolo/internal/clipboard"
	"github.com/undeadops/yolo/internal/imageprep"
)

const maxImagesPerMessage = 6

var imageChipRE = regexp.MustCompile(`\[Image #(\d+)\]`)

var imageExtensions = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".tif": true, ".tiff": true, ".bmp": true,
}

// attachments holds the images behind the "[Image #N]" chips in the prompt box.
type attachments struct {
	next  int
	items map[int]imageprep.Image
}

func (a *attachments) add(img imageprep.Image) string {
	if a.items == nil {
		a.items = map[int]imageprep.Image{}
	}
	a.next++
	a.items[a.next] = img
	return fmt.Sprintf("[Image #%d]", a.next)
}

// referenced returns the images whose chips are still in text, in the order
// they appear. A chip the user deleted drops its image.
func (a *attachments) referenced(text string) []imageprep.Image {
	type found struct {
		pos int
		img imageprep.Image
	}
	var hits []found
	seen := map[int]bool{}
	for _, loc := range imageChipRE.FindAllStringSubmatchIndex(text, -1) {
		id, _ := strconv.Atoi(text[loc[2]:loc[3]])
		if img, ok := a.items[id]; ok && !seen[id] {
			seen[id] = true
			hits = append(hits, found{loc[0], img})
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].pos < hits[j].pos })
	out := make([]imageprep.Image, len(hits))
	for i, h := range hits {
		out[i] = h.img
	}
	return out
}

func (a *attachments) clear() { a.items = nil }

func fileParts(images []imageprep.Image) []fantasy.FilePart {
	parts := make([]fantasy.FilePart, len(images))
	for i, img := range images {
		parts[i] = fantasy.FilePart{Filename: img.Name, MediaType: img.MediaType, Data: img.Data}
	}
	return parts
}

// imageReady carries a loaded image (or the reason there is none) back to the UI.
type imageReady struct {
	img imageprep.Image
	err error
}

// pasteClipboardImage reads the system clipboard in the background.
func pasteClipboardImage() tea.Cmd {
	return func() tea.Msg {
		data, err := clipboard.ReadImage(context.Background())
		if err != nil {
			return imageReady{err: err}
		}
		img, err := imageprep.Prepare(data, "clipboard")
		return imageReady{img: img, err: err}
	}
}

// loadImageFile reads and prepares an image file in the background.
func loadImageFile(path string) tea.Cmd {
	return func() tea.Msg {
		data, err := os.ReadFile(path)
		if err != nil {
			return imageReady{err: err}
		}
		img, err := imageprep.Prepare(data, filepath.Base(path))
		return imageReady{img: img, err: err}
	}
}

// imagePaths returns the image files named by pasted text, if every line of it
// is one. Dragging a file into a terminal pastes its path, often quoted or with
// backslash-escaped spaces.
func imagePaths(content string) []string {
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(content), "\n") {
		path, ok := imagePath(line)
		if !ok {
			return nil
		}
		paths = append(paths, path)
	}
	return paths
}

func imagePath(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", false
	}
	if len(line) >= 2 && (line[0] == '\'' || line[0] == '"') && line[len(line)-1] == line[0] {
		line = line[1 : len(line)-1]
	}
	line = strings.TrimPrefix(line, "file://")
	line = strings.NewReplacer(`\ `, " ", `\(`, "(", `\)`, ")", `\'`, "'").Replace(line)
	if rest, ok := strings.CutPrefix(line, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			line = filepath.Join(home, rest)
		}
	}
	if !filepath.IsAbs(line) || !imageExtensions[strings.ToLower(filepath.Ext(line))] {
		return "", false
	}
	if info, err := os.Stat(line); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return line, true
}

// visionState is whether the selected model accepts images. known is false
// when the server did not say, in which case an image is tried anyway.
type visionState struct{ supported, known bool }

// selectModel switches the model and checks what it can do, once. The answer
// is remembered until another model is selected.
func (m *Model) selectModel(ref string) {
	m.modelRef = ref
	m.resolveVision()
	if m.eng.Activity != nil && m.sessionID != "" {
		m.eng.Activity.Session(m.sessionID, ref) // a resumed pane should reopen on this model
	}
}

// resolveVision asks the engine about the selected model. The engine answers
// from what the server reported; when it has not answered yet, the state stays
// unknown and is resolved again when the server's answer arrives.
func (m *Model) resolveVision() {
	supported, known := m.eng.Vision(m.modelRef)
	m.vision = visionState{supported: supported, known: known}
}

// visionRefusal returns a message when the selected model cannot see images.
func (m *Model) visionRefusal() string {
	if m.vision.known && !m.vision.supported {
		return fmt.Sprintf("%s cannot see images. Switch to a vision model with /model (oMLX marks them as vlm).", m.modelRef)
	}
	return ""
}

// attach puts a loaded image in the prompt box as a chip.
func (m *Model) attach(msg imageReady) {
	switch {
	case errors.Is(msg.err, clipboard.ErrNoImage):
		m.notice("there is no image on the clipboard. Copy one (or a screenshot) first; text pastes with your terminal's own paste shortcut.")
	case msg.err != nil:
		m.blocks = append(m.blocks, block{kind: blockError, text: "image: " + msg.err.Error()})
		m.refresh()
	case len(m.attachmentsInBox()) >= maxImagesPerMessage:
		m.notice(fmt.Sprintf("at most %d images per message", maxImagesPerMessage))
	default:
		if why := m.visionRefusal(); why != "" {
			m.notice(why)
			return
		}
		m.input.InsertString(m.images.add(msg.img))
	}
}

func (m *Model) attachmentsInBox() []imageprep.Image { return m.images.referenced(m.input.Value()) }

// imageCommand handles /image PATH.
func (m *Model) imageCommand(arg string) tea.Cmd {
	if arg == "" {
		m.notice("usage: /image PATH. Attach an image file. ctrl+v pastes one from the clipboard, and dragging a file into the terminal works too.")
		return nil
	}
	path, ok := imagePath(arg)
	if !ok {
		m.notice(fmt.Sprintf("%q is not an image file I can read (use an absolute path or ~/..., ending in .png .jpg .gif .webp)", arg))
		return nil
	}
	return loadImageFile(path)
}
