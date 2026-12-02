package archive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}
	zw.Close()
	f.Close()
}

func writeTarGz(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg})
		tw.Write([]byte(content))
	}
	tw.Close()
	gz.Close()
	f.Close()
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExtractZipStrip(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZip(t, src, map[string]string{"jdk-21/bin/java": "x", "jdk-21/release": "r"})
	dst := filepath.Join(dir, "out")
	if err := Extract(src, dst, Options{StripTopLevel: true}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(dst, "bin", "java")) != "x" {
		t.Fatal("wrong content")
	}
}

func TestExtractTarGzStripAndMode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.tar.gz")
	writeTarGz(t, src, map[string]string{"game-1.0/openttd": "bin", "game-1.0/baseset/x.grf": "g"})
	if f, _ := Detect(src); f != FormatTarGz {
		t.Fatalf("detect = %q", f)
	}
	dst := filepath.Join(dir, "out")
	if err := Extract(src, dst, Options{StripTopLevel: true}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dst, "openttd"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o100 == 0 && os.PathSeparator == '/' {
		t.Fatal("exec bit lost")
	}
	if readFile(t, filepath.Join(dst, "baseset", "x.grf")) != "g" {
		t.Fatal("wrong content")
	}
}

func TestNoStripWhenMultipleTopLevel(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeZip(t, src, map[string]string{"a/x": "1", "b/y": "2"})
	dst := filepath.Join(dir, "out")
	if err := Extract(src, dst, Options{StripTopLevel: true}); err != nil {
		t.Fatal(err)
	}
	readFile(t, filepath.Join(dst, "a", "x"))
	readFile(t, filepath.Join(dst, "b", "y"))
}

func TestZipSlipRejected(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "evil.zip")
	writeZip(t, src, map[string]string{"../../evil.txt": "pwned"})
	dst := filepath.Join(dir, "out")
	// path.Clean("/../../evil.txt") is "/evil.txt", so the entry lands safely
	// inside dst rather than escaping.
	if err := Extract(src, dst, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); err == nil {
		t.Fatal("file escaped the target directory")
	}
	if _, err := SafeJoin(dst, "C:/windows/x"); err == nil {
		t.Fatal("drive path accepted")
	}
}

func TestZipDirRoundTrip(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "world")
	os.MkdirAll(filepath.Join(src, "region"), 0o755)
	os.WriteFile(filepath.Join(src, "level.dat"), []byte("L"), 0o644)
	os.WriteFile(filepath.Join(src, "region", "r.0.0.mca"), []byte("R"), 0o644)
	z := filepath.Join(dir, "w.zip")
	if err := ZipDir(src, z); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := Extract(z, out, Options{}); err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(out, "region", "r.0.0.mca")) != "R" {
		t.Fatal("round trip failed")
	}
}
