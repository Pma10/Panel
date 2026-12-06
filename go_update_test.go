package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNewerVersion(t *testing.T) {
	cases := []struct {
		current, latest string
		want            bool
	}{
		{"v1.0.0", "v1.0.1", true},
		{"v1.2.0", "v1.10.0", true},
		{"v1.0.0", "v1.0.0", false},
		{"v2.0.0", "v1.9.9", false},
		{"dev", "v1.0.0", true},
		{"v1.0.0-3-gabc", "v1.0.0", true},
		{"v1.0.0", "nightly", false},
	}
	for _, c := range cases {
		if got := newerVersion(c.current, c.latest); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %v", c.current, c.latest, got)
		}
	}
}

func TestReleaseDownloadAllowed(t *testing.T) {
	check := func(raw string, first, want bool) {
		u, _ := url.Parse(raw)
		if got := releaseDownloadAllowed(u, first); got != want {
			t.Errorf("%s first=%v: got %v", raw, first, got)
		}
	}
	check("https://github.com/Pma10/Panel/releases/download/v1.0.0/pconn-linux-amd64.tar.gz", true, true)
	check("https://github.com/someone/else/releases/download/v1/x", true, false)
	check("http://github.com/Pma10/Panel/releases/download/v1/x", true, false)
	check("https://release-assets.githubusercontent.com/x", false, true)
	check("https://release-assets.githubusercontent.com/x", true, false)
	check("https://evil.example/x", false, false)
}

func TestExtractBinary(t *testing.T) {
	dir := t.TempDir()
	name, payload := "pconn", []byte("binary")
	archive := filepath.Join(dir, "release.tar.gz")
	if runtime.GOOS == "windows" {
		name, archive = "pconn.exe", filepath.Join(dir, "release.zip")
		f, _ := os.Create(archive)
		zw := zip.NewWriter(f)
		w, _ := zw.Create("README.md")
		w.Write([]byte("x"))
		w, _ = zw.Create(name)
		w.Write(payload)
		zw.Close()
		f.Close()
	} else {
		f, _ := os.Create(archive)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(payload)), Typeflag: tar.TypeReg})
		tw.Write(payload)
		tw.Close()
		gz.Close()
		f.Close()
	}
	dest := filepath.Join(dir, "out")
	if err := extractBinary(archive, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); string(got) != string(payload) {
		t.Fatalf("extracted %q", got)
	}
	empty := filepath.Join(dir, "empty.zip")
	f, _ := os.Create(empty)
	zip.NewWriter(f).Close()
	f.Close()
	if runtime.GOOS == "windows" && extractBinary(empty, dest) == nil {
		t.Fatal("archive without the binary was accepted")
	}
}

// TestApplyInstallsVerifiedRelease runs the whole update against a fake
// GitHub: download, checksum, test-run of a real binary, swap, restart signal.
func TestApplyInstallsVerifiedRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a panel binary")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "pconn")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	os.WriteFile(exe, []byte("old"), 0755)
	built := filepath.Join(t.TempDir(), filepath.Base(exe))
	if out, err := exec.Command("go", "build", "-ldflags=-X main.version=v9.9.9", "-o", built, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	binary, _ := os.ReadFile(built)
	var archive bytes.Buffer
	if runtime.GOOS == "windows" {
		zw := zip.NewWriter(&archive)
		w, _ := zw.Create("pconn.exe")
		w.Write(binary)
		zw.Close()
	} else {
		gz := gzip.NewWriter(&archive)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(&tar.Header{Name: "pconn", Mode: 0755, Size: int64(len(binary)), Typeflag: tar.TypeReg})
		tw.Write(binary)
		tw.Close()
		gz.Close()
	}
	sum := sha256.Sum256(archive.Bytes())
	digest := "sha256:" + hex.EncodeToString(sum[:])
	assetURL := "https://github.com/Pma10/Panel/releases/download/v9.9.9/" + releaseAssetName()
	originalClient, originalExe := officialClient, executablePath
	defer func() { officialClient, executablePath = originalClient, originalExe }()
	executablePath = func() (string, error) { return exe, nil }
	if selfUpdateBlocker() != "" {
		t.Skip(selfUpdateBlocker())
	}
	officialClient = &http.Client{CheckRedirect: originalClient.CheckRedirect, Transport: templateRoundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case releaseAPI:
			body, _ := json.Marshal(map[string]any{"tag_name": "v9.9.9", "assets": []map[string]any{
				{"name": releaseAssetName(), "browser_download_url": assetURL, "size": archive.Len(), "digest": digest}}})
			return jsonUpstream(200, body), nil
		case assetURL:
			res := &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://release-assets.githubusercontent.com/a"}}, Body: io.NopCloser(bytes.NewReader(nil))}
			return res, nil
		case "https://release-assets.githubusercontent.com/a":
			return jsonUpstream(200, archive.Bytes()), nil
		}
		t.Errorf("unexpected request %s", r.URL)
		return jsonUpstream(404, nil), nil
	})}
	u := newUpdater()
	tag, err := u.apply(context.Background())
	if err != nil || tag != "v9.9.9" {
		t.Fatalf("apply: %q %v", tag, err)
	}
	if got, _ := os.ReadFile(exe); !bytes.Equal(got, binary) {
		t.Fatal("binary was not swapped in")
	}
	if old, _ := os.ReadFile(exe + ".old"); string(old) != "old" {
		t.Fatal("previous binary was not kept")
	}
	select {
	case <-u.restartCh:
	default:
		t.Fatal("restart was not requested")
	}
}
