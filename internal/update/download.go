package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Overridable in tests.
var (
	apiBase      = "https://api.github.com"
	downloadBase = "https://github.com"
	httpClient   = http.DefaultClient
)

func httpGet(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return resp, nil
}

// httpLatestTag reads the latest release's tag from the public GitHub API.
func httpLatestTag(ctx context.Context) (string, error) {
	resp, err := httpGet(ctx, fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, Repo))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var rel struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", err
	}
	return rel.TagName, nil
}

// httpDownload fetches the release archive and checksums.txt over plain HTTPS
// into dir, and verifies the archive's sha256. It returns the archive path.
func httpDownload(ctx context.Context, tag, archive, dir string) (string, error) {
	base := fmt.Sprintf("%s/%s/releases/download/%s", downloadBase, Repo, tag)
	archivePath := filepath.Join(dir, archive)
	if err := fetchFile(ctx, base+"/"+archive, archivePath); err != nil {
		return "", err
	}
	sumsPath := filepath.Join(dir, "checksums.txt")
	if err := fetchFile(ctx, base+"/checksums.txt", sumsPath); err != nil {
		return "", err
	}
	if err := verifyChecksum(archivePath, sumsPath); err != nil {
		return "", err
	}
	return archivePath, nil
}

func fetchFile(ctx context.Context, url, dest string) error {
	resp, err := httpGet(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// verifyChecksum checks file against its entry in a checksums.txt of
// "<sha256>  <name>" lines.
func verifyChecksum(file, sums string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))

	sf, err := os.Open(sums)
	if err != nil {
		return err
	}
	defer sf.Close()
	name := filepath.Base(file)
	sc := bufio.NewScanner(sf)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 2 && fields[1] == name {
			if fields[0] != got {
				return fmt.Errorf("checksum mismatch for %s", name)
			}
			return nil
		}
	}
	return fmt.Errorf("no checksum listed for %s", name)
}
