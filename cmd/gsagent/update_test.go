package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.0.0", "v0.3.0", 1},
		{"v0.3.0", "v1.0.0", -1},
		{"v1.2.3", "1.2.3", 0},
		{"v1.10.0", "v1.9.9", 1},
		{"v1.0.0", "dev", 1},
		{"dev", "v1.0.0", -1},
		{"v1.0.1-rc1", "v1.0.0", 1},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func tarGz(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractBinary(t *testing.T) {
	arch := tarGz(t, map[string]string{
		"gsagent-v1.0.0-linux-amd64/README.md":    "readme",
		"gsagent-v1.0.0-linux-amd64/docs/gsagent": "not me",
		"gsagent-v1.0.0-linux-amd64/gsagent":      "BINARY",
		"gsagent-v1.0.0-linux-amd64/install.sh":   "#!/bin/sh",
	})
	got, err := extractBinary(arch, "tar.gz")
	if err != nil || string(got) != "BINARY" {
		t.Fatalf("got %q, %v", got, err)
	}
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("gsagent-v1.0.0-windows-amd64/gsagent.exe")
	w.Write([]byte("EXE"))
	zw.Close()
	got, err = extractBinary(zbuf.Bytes(), "zip")
	if err != nil || string(got) != "EXE" {
		t.Fatalf("zip: got %q, %v", got, err)
	}
}

func TestVerifyChecksum(t *testing.T) {
	data := []byte("hello")
	sum := sha256.Sum256(data)
	sums := []byte(hex.EncodeToString(sum[:]) + "  a.tar.gz\n" + strings.Repeat("0", 64) + "  b.zip\n")
	if err := verifyChecksum(sums, "a.tar.gz", data); err != nil {
		t.Fatal(err)
	}
	if err := verifyChecksum(sums, "b.zip", data); err == nil {
		t.Fatal("bad checksum accepted")
	}
	if err := verifyChecksum(sums, "c.zip", data); err == nil {
		t.Fatal("missing entry accepted")
	}
}

func TestUpdaterDownloadsAssets(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Path {
		case "/repos/o/r/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v9.0.0","assets":[{"name":"SHA256SUMS","url":"%s/assets/1"}]}`, srv.URL)
		case "/assets/1":
			if r.Header.Get("Accept") != "application/octet-stream" {
				http.Error(w, "accept", 400)
				return
			}
			w.Write([]byte("sums"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	u := &updater{repo: "o/r", token: "tok", client: srv.Client(), apiBase: srv.URL}
	rel, err := u.release("")
	if err != nil || rel.TagName != "v9.0.0" {
		t.Fatalf("release: %v %v", rel, err)
	}
	data, err := u.asset(rel, "SHA256SUMS")
	if err != nil || string(data) != "sums" {
		t.Fatalf("asset: %q %v", data, err)
	}
	if _, err := u.asset(rel, "nope"); err == nil {
		t.Fatal("missing asset accepted")
	}
	u.token = ""
	if _, err := u.release(""); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("want hint about private repos, got %v", err)
	}
}

func TestReplaceExecutable(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "gsagent")
	os.WriteFile(exe, []byte("old"), 0o755)
	if err := replaceExecutable(exe, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new" {
		t.Fatalf("got %q", b)
	}
}

func TestFirstRunSetup(t *testing.T) {
	dir := t.TempDir()
	for _, r := range roles {
		if err := firstRunSetup(r, dir, ""); err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
	}
	for _, f := range []string{"agent.json", "panel.json", "relay.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s not created: %v", f, err)
		}
	}
	// A second run keeps what exists and doesn't fail.
	if err := firstRunSetup(roles[0], dir, ""); err != nil {
		t.Fatal(err)
	}
}

func TestDataDirFromArgs(t *testing.T) {
	if got := dataDirFromArgs([]string{"serve", "--data", `C:\x`, "--listen", "a:1"}); got != `C:\x` {
		t.Fatal(got)
	}
	if got := dataDirFromArgs([]string{"relay", "--data=/d"}); got != "/d" {
		t.Fatal(got)
	}
}
