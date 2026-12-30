package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSemverLess(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"v0.1.0", "v0.2.0", true},
		{"v0.2.0", "v0.1.0", false},
		{"v0.1.0", "v0.1.0", false},
		{"v0.9.0", "v0.10.0", true},
		{"v0.1.0-5-gabc123", "v0.1.0", false},
		{"1.2.3", "1.2.4", true},
	}
	for _, c := range cases {
		if got := semverLess(c.a, c.b); got != c.want {
			t.Errorf("semverLess(%q,%q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

func writeTarball(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
}

func TestExtractBinariesReplacesExisting(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "yolo.tar.gz")
	writeTarball(t, tgz, map[string]string{"yolo_0.2.0_darwin_arm64/yolo": "new-binary", "README.md": "docs"})
	dest := filepath.Join(dir, "bin")
	os.MkdirAll(dest, 0o755)
	os.WriteFile(filepath.Join(dest, "yolo"), []byte("old-binary"), 0o755)

	if err := extractBinaries(tgz, dest, "yolo"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dest, "yolo"))
	info, _ := os.Stat(filepath.Join(dest, "yolo"))
	if string(got) != "new-binary" || info.Mode().Perm() != 0o755 {
		t.Fatalf("content=%q mode=%v", got, info.Mode())
	}
	if _, err := os.Stat(filepath.Join(dest, "README.md")); err == nil {
		t.Fatal("unrequested files must not be extracted")
	}
	entries, _ := os.ReadDir(dest)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestExtractBinariesMissingFile(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "x.tar.gz")
	writeTarball(t, tgz, map[string]string{"other": "x"})
	if err := extractBinaries(tgz, dir, "yolo"); err == nil {
		t.Fatal("expected error when the binary is absent")
	}
}

func TestCheckForUpdateUsesFreshCache(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := Version
	defer func() { Version = old }()

	var msgs []string
	logf := func(f string, a ...any) { msgs = append(msgs, f) }

	writeCache(cache{CheckedAt: time.Now(), Latest: "v9.9.9"})
	for _, v := range []string{"dev", "", "71114c6-dirty"} {
		Version = v
		CheckForUpdate(logf)
		if len(msgs) != 0 {
			t.Fatalf("source build %q must stay quiet", v)
		}
	}

	Version = "v0.1.0"
	CheckForUpdate(logf) // fresh cache: no gh call, notice from cache
	if len(msgs) != 1 || !strings.Contains(msgs[0], "behind") {
		t.Fatalf("msgs = %v", msgs)
	}

	msgs = nil
	Version = "v9.9.9"
	CheckForUpdate(logf)
	if len(msgs) != 0 {
		t.Fatal("up-to-date build must stay quiet")
	}
}

func TestHTTPDownloadVerifiesChecksum(t *testing.T) {
	archive := []byte("archive-bytes")
	sum := sha256.Sum256(archive)
	sums := hex.EncodeToString(sum[:]) + "  yolo_1.0.0_linux_amd64.tar.gz\n"

	mux := http.NewServeMux()
	mux.HandleFunc("/"+Repo+"/releases/download/v1.0.0/yolo_1.0.0_linux_amd64.tar.gz", func(w http.ResponseWriter, _ *http.Request) { w.Write(archive) })
	mux.HandleFunc("/"+Repo+"/releases/download/v1.0.0/checksums.txt", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, sums) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	old := downloadBase
	downloadBase = srv.URL
	defer func() { downloadBase = old }()

	path, err := httpDownload(context.Background(), "v1.0.0", "yolo_1.0.0_linux_amd64.tar.gz", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !bytes.Equal(b, archive) {
		t.Fatalf("archive content = %q", b)
	}

	sums = strings.Repeat("0", 64) + "  yolo_1.0.0_linux_amd64.tar.gz\n"
	if _, err := httpDownload(context.Background(), "v1.0.0", "yolo_1.0.0_linux_amd64.tar.gz", t.TempDir()); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("want checksum mismatch, got %v", err)
	}
}

func TestHTTPLatestTag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+Repo+"/releases/latest" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"tag_name":"v1.2.3"}`)
	}))
	defer srv.Close()
	old := apiBase
	apiBase = srv.URL
	defer func() { apiBase = old }()

	if tag, err := httpLatestTag(context.Background()); err != nil || tag != "v1.2.3" {
		t.Fatalf("tag = %q, err = %v", tag, err)
	}
}
