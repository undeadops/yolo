package permission

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/undeadops/yolo/internal/tools"
)

func TestPrompter(t *testing.T) {
	p := NewPrompter(strings.NewReader("y\nn\na\n"), io.Discard)
	ctx := context.Background()
	want := []bool{true, false, true, true}
	for i, w := range want {
		got, err := p.Approve(ctx, "bash", "ls")
		if err != nil || got != w {
			t.Fatalf("call %d: got %v, %v want %v", i, got, err, w)
		}
	}
}

func TestPrompterDeniesOnEOF(t *testing.T) {
	p := NewPrompter(strings.NewReader(""), io.Discard)
	if ok, _ := p.Approve(context.Background(), "bash", "ls"); ok {
		t.Fatal("EOF must deny")
	}
}

func TestPrompterAsk(t *testing.T) {
	ctx := context.Background()
	opts := []string{"red", "blue"}
	for in, want := range map[string]tools.Answer{
		"2\n":         {Text: "blue"},
		"purple\n":    {Text: "purple"},
		"7\n":         {Text: "7"}, // out of range: treated as typed text
		"\n":          {Dismissed: true},
		"":            {Dismissed: true}, // EOF
		"  green  \n": {Text: "green"},
	} {
		var out strings.Builder
		p := NewPrompter(strings.NewReader(in), &out)
		got, err := p.Ask(ctx, "Pick one?", opts)
		if err != nil || got != want {
			t.Errorf("input %q: got %+v %v, want %+v", in, got, err, want)
		}
		if !strings.Contains(out.String(), "? Pick one?") || !strings.Contains(out.String(), "2) blue") {
			t.Errorf("prompt text = %q", out.String())
		}
	}
	var out strings.Builder
	got, _ := NewPrompter(strings.NewReader("free text\n"), &out).Ask(ctx, "Why?", nil)
	if got.Text != "free text" || strings.Contains(out.String(), "1)") {
		t.Fatalf("free-text question: %+v %q", got, out.String())
	}
}

func TestPrompterSharesOneReaderForApprovalsAndQuestions(t *testing.T) {
	p := NewPrompter(strings.NewReader("y\nblue\nn\n"), io.Discard)
	ctx := context.Background()
	if ok, _ := p.Approve(ctx, "bash", "ls"); !ok {
		t.Fatal("first answer approves")
	}
	if a, _ := p.Ask(ctx, "color?", nil); a.Text != "blue" {
		t.Fatalf("answer = %+v", a)
	}
	if ok, _ := p.Approve(ctx, "write_file", "x"); ok {
		t.Fatal("third answer denies")
	}
}
