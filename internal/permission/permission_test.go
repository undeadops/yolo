package permission

import (
	"context"
	"io"
	"strings"
	"testing"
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
