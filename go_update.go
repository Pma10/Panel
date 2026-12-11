package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// One-click panel update: the latest GitHub release is downloaded, its
// SHA-256 checked against the digest GitHub publishes for the asset, the new
// binary test-run, and swapped in next to the running one. The panel then
// restarts itself; managed servers keep running and are reattached.
const releaseRepo = "Pma10/Panel"

var releaseAPI = "https://api.github.com/repos/" + releaseRepo + "/releases/latest"

// executablePath is swapped in tests so they never replace the test binary.
var executablePath = os.Executable
var semverPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)

type releaseInfo struct {
	Tag    string `json:"tag_name"`
	Name   string `json:"name"`
	Body   string `json:"body"`
	URL    string `json:"html_url"`
	Assets []struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

type updater struct {
	mu        sync.Mutex
	checked   time.Time
	latest    *releaseInfo
	checkErr  error
	busy      bool
	restartCh chan struct{}
}

func newUpdater() *updater { return &updater{restartCh: make(chan struct{}, 1)} }

func releaseAssetName() string {
	if runtime.GOOS == "windows" {
		return "panel-windows-" + runtime.GOARCH + ".zip"
	}
	return "panel-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
}

// newerVersion reports whether latest should replace current. Builds that
// are not a release (dev, commit hashes) can always move to a release.
func newerVersion(current, latest string) bool {
	l := semverPattern.FindStringSubmatch(latest)
	if l == nil {
		return false
	}
	c := semverPattern.FindStringSubmatch(current)
	if c == nil {
		return true
	}
	for i := 1; i <= 3; i++ {
		a, _ := strconv.Atoi(l[i])
		b, _ := strconv.Atoi(c[i])
		if a != b {
			return a > b
		}
	}
	return false
}

// selfUpdateBlocker explains why this install cannot replace its own binary,
// or returns "" when it can.
func selfUpdateBlocker() string {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return "Docker로 실행 중입니다. 새 이미지를 받아 컨테이너를 다시 만드세요."
	}
	exe, err := executablePath()
	if err != nil {
		return "실행 파일 위치를 확인할 수 없습니다."
	}
	probe, err := os.CreateTemp(filepath.Dir(exe), ".panel-update-probe-*")
	if err != nil {
		return "패널이 자기 실행 파일 폴더에 쓸 수 없습니다. 서비스 설치라면 scripts/panelctl-linux.sh로 한 번 업데이트하면 이후부터 버튼으로 됩니다."
	}
	name := probe.Name()
	probe.Close()
	os.Remove(name)
	return ""
}

func (u *updater) status(ctx context.Context) map[string]any {
	u.mu.Lock()
	stale := time.Since(u.checked) > 10*time.Minute
	u.mu.Unlock()
	if stale {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var info releaseInfo
		data, err := officialGET(ctx, releaseAPI, 1<<20)
		if err == nil && json.Unmarshal(data, &info) != nil {
			err = apiError{502, "GitHub 릴리스 정보를 해석할 수 없습니다."}
		}
		u.mu.Lock()
		u.checked, u.checkErr = time.Now(), err
		if err == nil {
			u.latest = &info
		}
		u.mu.Unlock()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	result := map[string]any{"current": version, "os": runtime.GOOS + "/" + runtime.GOARCH}
	if u.checkErr != nil {
		result["error"] = u.checkErr.Error()
	}
	if u.latest != nil {
		result["latest"], result["url"], result["notes"] = u.latest.Tag, u.latest.URL, u.latest.Body
		result["available"] = newerVersion(version, u.latest.Tag)
	}
	result["blocker"] = selfUpdateBlocker()
	return result
}

// apply downloads and swaps in the latest release, then asks main to restart.
func (u *updater) apply(ctx context.Context) (string, error) {
	u.mu.Lock()
	if u.busy {
		u.mu.Unlock()
		return "", apiError{409, "업데이트가 이미 진행 중입니다."}
	}
	u.busy = true
	u.checked = time.Time{} // always re-read the release before installing
	u.mu.Unlock()
	defer func() { u.mu.Lock(); u.busy = false; u.mu.Unlock() }()
	if blocker := selfUpdateBlocker(); blocker != "" {
		return "", apiError{409, blocker}
	}
	u.status(ctx)
	u.mu.Lock()
	info, checkErr := u.latest, u.checkErr
	u.mu.Unlock()
	if checkErr != nil {
		return "", checkErr
	}
	if info == nil || !newerVersion(version, info.Tag) {
		return "", apiError{409, "이미 최신 버전입니다."}
	}
	want := releaseAssetName()
	var asset *struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"`
	}
	for i := range info.Assets {
		if info.Assets[i].Name == want {
			asset = &info.Assets[i]
		}
	}
	if asset == nil {
		return "", apiError{404, "이 OS용 릴리스 파일이 없습니다: " + want}
	}
	if !strings.HasPrefix(asset.Digest, "sha256:") {
		return "", apiError{502, "릴리스 파일의 체크섬이 공개되지 않아 설치하지 않습니다."}
	}
	exe, err := executablePath()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	archive, _, err := fetchVerified(ctx, resolvedJar{URL: asset.URL, Size: asset.Size, Algorithm: "sha256",
		Hash: strings.ToLower(strings.TrimPrefix(asset.Digest, "sha256:"))}, releaseDownloadAllowed, filepath.Dir(exe))
	if archive != "" {
		defer os.Remove(archive)
	}
	if err != nil {
		return "", err
	}
	next := exe + ".next"
	if err := extractBinary(archive, next); err != nil {
		os.Remove(next)
		return "", err
	}
	// Refuse a binary that does not even start on this machine.
	out, err := exec.CommandContext(ctx, next, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(out), strings.TrimPrefix(info.Tag, "v")) {
		os.Remove(next)
		return "", apiError{502, "새 버전이 이 컴퓨터에서 실행되지 않아 업데이트를 취소했습니다."}
	}
	old := exe + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		os.Remove(next)
		return "", err
	}
	if err := os.Rename(next, exe); err != nil {
		_ = os.Rename(old, exe)
		return "", err
	}
	select {
	case u.restartCh <- struct{}{}:
	default:
	}
	return info.Tag, nil
}

// GitHub release downloads redirect from github.com to its asset CDN.
func releaseDownloadAllowed(u *url.URL, first bool) bool {
	if u.Scheme != "https" || u.User != nil {
		return false
	}
	if first {
		return u.Host == "github.com" && strings.HasPrefix(u.Path, "/"+releaseRepo+"/releases/download/")
	}
	return u.Host == "objects.githubusercontent.com" || u.Host == "release-assets.githubusercontent.com"
}

// extractBinary takes the single panel executable out of a release archive.
func extractBinary(archive, dest string) error {
	want := "panel"
	if runtime.GOOS == "windows" {
		want = "panel.exe"
	}
	write := func(r io.Reader) error {
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, io.LimitReader(r, 256<<20))
		if closeErr := out.Close(); copyErr == nil {
			copyErr = closeErr
		}
		return copyErr
	}
	if strings.HasSuffix(archive, ".zip") || runtime.GOOS == "windows" {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			return apiError{502, "릴리스 압축 파일을 읽을 수 없습니다."}
		}
		defer zr.Close()
		for _, f := range zr.File {
			if f.Name == want {
				rc, err := f.Open()
				if err != nil {
					return err
				}
				defer rc.Close()
				return write(rc)
			}
		}
		return apiError{502, "릴리스 파일에 " + want + "이 없습니다."}
	}
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return apiError{502, "릴리스 압축 파일을 읽을 수 없습니다."}
	}
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return apiError{502, "릴리스 파일에 " + want + "이 없습니다."}
		}
		if err != nil {
			return apiError{502, "릴리스 압축 파일이 손상되었습니다."}
		}
		if header.Name == want && header.Typeflag == tar.TypeReg {
			return write(tr)
		}
	}
}

// waitForRestart retries an action that the previous panel still holds
// (data lock, listen port) for a few seconds after a self-restart.
func waitForRestart[T any](attempt func() (T, error)) (T, error) {
	value, err := attempt()
	if err == nil || os.Getenv("PANEL_RESTARTED") == "" {
		return value, err
	}
	for i := 0; i < 40 && err != nil; i++ {
		time.Sleep(250 * time.Millisecond)
		value, err = attempt()
	}
	if err != nil {
		err = fmt.Errorf("after update restart: %w", err)
	}
	return value, err
}
