package update

import (
	"archive/tar"
	"compress/gzip"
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
