// Package update checks for newer GitHub releases and replaces the running
// binary. Downloads use plain HTTPS from the public repo and fall back to the
// authenticated gh CLI, so a private fork works without embedding a token.
package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Repo is the GitHub repository releases are cut from.
const Repo = "undeadops/yolo"

// Version is set at build time by -ldflags; "dev" means a source build.
var Version = "dev"

// IsRelease reports whether this binary carries a release version (v1.2.3)
// rather than "dev" or a bare git hash from a source build.
func IsRelease() bool {
	_, ok := parseSemver(Version)
	return ok
}

const checkInterval = 24 * time.Hour

type cache struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
}

func stateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "yolo")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "yolo")
	}
	return filepath.Join(home, ".local", "state", "yolo")
}

func cachePath() string { return filepath.Join(stateDir(), "update-check.json") }

// CheckForUpdate logs a one-line notice when the running binary is behind the
// latest release. It is best-effort and quiet: a dev build, a missing gh, an
// offline machine, or a repo with no releases all produce no notice. The
// lookup is cached for 24h, so most calls only read a file.
func CheckForUpdate(logf func(string, ...any)) {
	if !IsRelease() {
		return
	}
	c := readCache()
	if time.Since(c.CheckedAt) > checkInterval {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		latest, err := latestTag(ctx)
		cancel()
		c.CheckedAt = time.Now() // record the attempt either way, so we wait a day
		if err == nil && latest != "" {
			c.Latest = latest
		}
		writeCache(c)
	}
	if c.Latest != "" && semverLess(Version, c.Latest) {
		logf("yolo %s is behind the latest release %s; run 'yolo update'", Version, c.Latest)
	}
}

func readCache() cache {
	var c cache
	if b, err := os.ReadFile(cachePath()); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

func writeCache(c cache) {
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(cachePath()), 0o700)
	_ = os.WriteFile(cachePath(), b, 0o600)
}

// latestTag returns the latest release's tag (e.g. "v0.1.0"), over plain HTTPS
// first and through gh if that fails.
func latestTag(ctx context.Context) (string, error) {
	if tag, err := httpLatestTag(ctx); err == nil && tag != "" {
		return tag, nil
	}
	return ghLatestTag(ctx)
}

func ghLatestTag(ctx context.Context) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", "release", "view", "--repo", Repo, "--json", "tagName", "-q", ".tagName")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("gh release view: %v (%s)", err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// SelfUpdate downloads the latest release for this OS and arch and installs
// the yolo binary into destDir. The swap is atomic, so replacing the running
// binary is safe. It refreshes the update cache on success.
func SelfUpdate(ctx context.Context, destDir string, logf func(string, ...any)) error {
	pattern := fmt.Sprintf("yolo_*_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	tmp, err := os.MkdirTemp("", "yolo-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	logf("fetching latest %s from %s ...", pattern, Repo)
	archive, err := downloadLatest(ctx, pattern, tmp)
	if err != nil {
		return err
	}
	if err := extractBinaries(archive, destDir, "yolo"); err != nil {
		return err
	}
	if latest, err := latestTag(ctx); err == nil && latest != "" {
		writeCache(cache{CheckedAt: time.Now(), Latest: latest})
	}
	logf("installed yolo -> %s", destDir)
	return nil
}

// downloadLatest fetches the latest archive matching pattern into dir, over
// plain HTTPS with a checksum check, falling back to gh for private repos.
func downloadLatest(ctx context.Context, pattern, dir string) (string, error) {
	tag, err := httpLatestTag(ctx)
	if err == nil && tag != "" {
		name := fmt.Sprintf("yolo_%s_%s_%s.tar.gz", strings.TrimPrefix(tag, "v"), runtime.GOOS, runtime.GOARCH)
		path, herr := httpDownload(ctx, tag, name, dir)
		if herr == nil {
			return path, nil
		}
		err = herr
	}
	path, ghErr := ghDownload(ctx, pattern, dir)
	if ghErr != nil {
		return "", fmt.Errorf("https download failed (%v); %v", err, ghErr)
	}
	return path, nil
}

func ghDownload(ctx context.Context, pattern, dir string) (string, error) {
	var errb bytes.Buffer
	dl := exec.CommandContext(ctx, "gh", "release", "download", "--repo", Repo, "--pattern", pattern, "--dir", dir)
	dl.Stderr = &errb
	if err := dl.Run(); err != nil {
		return "", fmt.Errorf("gh release download failed: %v (%s)", err, strings.TrimSpace(errb.String()))
	}
	matches, _ := filepath.Glob(filepath.Join(dir, pattern))
	if len(matches) == 0 {
		return "", fmt.Errorf("no artifact matched %s in the latest release", pattern)
	}
	return matches[0], nil
}

// extractBinaries pulls the named regular files out of a .tar.gz into destDir,
// mode 0755, via a temp file and rename so replacing a running binary is
// atomic and avoids ETXTBSY.
func extractBinaries(tgz, destDir string, want ...string) error {
	f, err := os.Open(tgz)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	wanted := make(map[string]bool, len(want))
	for _, w := range want {
		wanted[w] = true
	}
	got := 0
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || !wanted[filepath.Base(h.Name)] {
			continue
		}
		if err := writeExecutable(tr, filepath.Join(destDir, filepath.Base(h.Name))); err != nil {
			return err
		}
		got++
	}
	if got < len(want) {
		return fmt.Errorf("archive did not contain all of %v (found %d)", want, got)
	}
	return nil
}

func writeExecutable(r io.Reader, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".yolo-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

// parseSemver returns MAJOR.MINOR.PATCH of a tag like "v0.1.0", ignoring any
// -prerelease or +build suffix.
func parseSemver(s string) (v [3]int, ok bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	for i := 0; i < 3 && i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// semverLess reports whether a is an older version than b.
func semverLess(a, b string) bool {
	av, aok := parseSemver(a)
	bv, bok := parseSemver(b)
	if !aok || !bok {
		return a != b && b != ""
	}
	for i := range av {
		if av[i] != bv[i] {
			return av[i] < bv[i]
		}
	}
	return false
}
