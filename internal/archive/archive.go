// Package archive extracts and creates the archive formats game servers ship in
// (zip, tar, tar.gz, tar.xz) safely, without letting entries escape the target
// directory.
package archive

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ulikunitz/xz"
)

// Format is a detected archive format.
type Format string

const (
	FormatUnknown Format = ""
	FormatZip     Format = "zip"
	FormatTar     Format = "tar"
	FormatTarGz   Format = "tar.gz"
	FormatTarXz   Format = "tar.xz"
)

// Detect sniffs the archive format of a file from its magic bytes.
func Detect(file string) (Format, error) {
	f, err := os.Open(file)
	if err != nil {
		return FormatUnknown, err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")) || bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return FormatZip, nil
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return FormatTarGz, nil
	case bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return FormatTarXz, nil
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		return FormatTar, nil
	}
	return FormatUnknown, nil
}

// Options control extraction.
type Options struct {
	// StripTopLevel removes a single top-level directory shared by every entry
	// (e.g. "jdk-21.0.5+11-jre/") so its contents land directly in the target.
	StripTopLevel bool
}

type entry struct {
	name   string // slash separated, cleaned
	isDir  bool
	isLink bool
	link   string
	mode   os.FileMode
	open   func() (io.ReadCloser, error)
}

// Extract unpacks src into destDir, auto-detecting the format.
func Extract(src, destDir string, opts Options) error {
	format, err := Detect(src)
	if err != nil {
		return err
	}
	switch format {
	case FormatZip:
		return extractZip(src, destDir, opts)
	case FormatTar, FormatTarGz, FormatTarXz:
		return extractTar(src, format, destDir, opts)
	}
	return fmt.Errorf("%s: unsupported archive format", filepath.Base(src))
}

func extractZip(src, destDir string, opts Options) error {
	zr, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer zr.Close()
	var entries []entry
	for _, f := range zr.File {
		f := f
		mode := f.Mode()
		e := entry{
			name:  f.Name,
			isDir: f.FileInfo().IsDir(),
			mode:  mode.Perm(),
			open:  func() (io.ReadCloser, error) { return f.Open() },
		}
		if mode&os.ModeSymlink != 0 {
			// Symlinks in zips are rare for game servers; skip them for safety.
			continue
		}
		entries = append(entries, e)
	}
	return writeEntries(entries, destDir, opts)
}

func openTar(src string, format Format) (*tar.Reader, io.Closer, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, nil, err
	}
	br := bufio.NewReaderSize(f, 1<<20)
	var r io.Reader = br
	switch format {
	case FormatTarGz:
		gz, err := gzip.NewReader(br)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = gz
	case FormatTarXz:
		xr, err := xz.NewReader(br)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = xr
	}
	return tar.NewReader(r), f, nil
}

// extractTar streams the archive twice: once to find the common top-level
// directory (when stripping) and once to write files. Tar streams are not
// seekable, and holding entries in memory would not scale to JRE-sized archives.
func extractTar(src string, format Format, destDir string, opts Options) error {
	strip := ""
	if opts.StripTopLevel {
		tr, c, err := openTar(src, format)
		if err != nil {
			return err
		}
		var names []string
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				c.Close()
				return err
			}
			names = append(names, h.Name)
		}
		c.Close()
		strip = commonTopDir(names)
	}
	tr, c, err := openTar(src, format)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		e := entry{name: h.Name, mode: os.FileMode(h.Mode).Perm()}
		switch h.Typeflag {
		case tar.TypeDir:
			e.isDir = true
		case tar.TypeReg, tar.TypeRegA:
		case tar.TypeSymlink:
			e.isLink = true
			e.link = h.Linkname
		default:
			continue
		}
		e.open = func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }
		if err := writeEntry(e, destDir, strip); err != nil {
			return err
		}
	}
}

func writeEntries(entries []entry, destDir string, opts Options) error {
	strip := ""
	if opts.StripTopLevel {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.name
		}
		strip = commonTopDir(names)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if err := writeEntry(e, destDir, strip); err != nil {
			return err
		}
	}
	return nil
}

// commonTopDir returns "dir/" when every entry sits under the same single
// top-level directory, or "" otherwise.
func commonTopDir(names []string) string {
	top := ""
	nested := false
	for _, n := range names {
		n = strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(n, `\`, "/")), "/")
		if n == "" {
			continue
		}
		first, _, hasSlash := strings.Cut(n, "/")
		if top == "" {
			top = first
		} else if first != top {
			return ""
		}
		if hasSlash {
			nested = true
		}
	}
	if top == "" || !nested {
		return ""
	}
	return top + "/"
}

// SafeJoin joins a slash-separated archive path onto dir, refusing paths that
// would escape it.
func SafeJoin(dir, name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	clean := path.Clean("/" + name)
	if clean == "/" {
		return dir, nil
	}
	if strings.Contains(clean, ":") {
		return "", fmt.Errorf("illegal path in archive: %q", name)
	}
	target := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	rel, err := filepath.Rel(dir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("illegal path in archive: %q", name)
	}
	return target, nil
}

func writeEntry(e entry, destDir, strip string) error {
	name := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(e.name, `\`, "/")), "/")
	if strip != "" {
		if name+"/" == strip {
			return nil
		}
		if !strings.HasPrefix(name, strip) {
			return nil
		}
		name = strings.TrimPrefix(name, strip)
	}
	if name == "" || name == "." {
		return nil
	}
	target, err := SafeJoin(destDir, name)
	if err != nil {
		return err
	}
	if e.isDir {
		return os.MkdirAll(target, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if e.isLink {
		// Only allow links that stay inside destDir.
		linkTarget := e.link
		if filepath.IsAbs(linkTarget) || path.IsAbs(linkTarget) {
			return nil
		}
		resolved := filepath.Join(filepath.Dir(target), filepath.FromSlash(linkTarget))
		if rel, err := filepath.Rel(destDir, resolved); err != nil || strings.HasPrefix(rel, "..") {
			return nil
		}
		_ = os.Remove(target)
		if err := os.Symlink(linkTarget, target); err != nil && !errors.Is(err, os.ErrExist) {
			// Symlinks may need privileges on Windows; skipping is acceptable.
			return nil
		}
		return nil
	}
	rc, err := e.open()
	if err != nil {
		return err
	}
	defer rc.Close()
	mode := e.mode
	if mode == 0 {
		mode = 0o644
	}
	mode |= 0o600
	_ = os.Remove(target)
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ZipDir writes the contents of dir into a zip file at dst. Paths inside the
// zip are relative to dir and use forward slashes. Files whose name matches
// one of the exclude glob patterns are skipped.
func ZipDir(dir, dst string, exclude ...string) error {
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	walkErr := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := filepath.ToSlash(rel)
		if info.IsDir() {
			_, err := zw.CreateHeader(&zip.FileHeader{Name: name + "/", Method: zip.Store, Modified: info.ModTime()})
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		for _, pat := range exclude {
			if ok, _ := filepath.Match(pat, info.Name()); ok {
				return nil
			}
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = name
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		f.Close()
		return err
	})
	if walkErr != nil {
		zw.Close()
		out.Close()
		os.Remove(dst)
		return walkErr
	}
	if err := zw.Close(); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	return out.Close()
}
