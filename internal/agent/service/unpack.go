package service

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/shopnexus/server/internal/platform/apperr"
)

// unpackLimits are what an upload may unpack to, and the errors that
// refuse it.
type unpackLimits struct {
	// broken, when set, is the error of a file whose bytes stop reading.
	broken   func(error) error
	files    int
	bytes    int64
	invalid  *apperr.Error
	tooLarge error
}

// unzip writes a zip's files into dir, refusing paths outside it, links
// and special files, and more than lim allows; it returns how many files
// and bytes it wrote.
func unzip(data []byte, dir string, lim unpackLimits) (files int, size int64, err error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return 0, 0, lim.invalid.WithReason("the file is no zip: " + err.Error())
	}
	var total int64
	count := 0
	for _, f := range zr.File {
		name := path.Clean(strings.ReplaceAll(f.Name, `\`, "/"))
		if f.FileInfo().IsDir() || strings.HasPrefix(name, "__MACOSX/") || path.Base(name) == ".DS_Store" {
			continue
		}
		if !fs.ValidPath(name) {
			return 0, 0, lim.invalid.WithReason(fmt.Sprintf("the zip holds a path outside its folder: %q", f.Name))
		}
		if !f.Mode().IsRegular() {
			return 0, 0, lim.invalid.WithReason(fmt.Sprintf("the zip holds a link or a special file: %q", f.Name))
		}
		count++
		if count > lim.files {
			return 0, 0, lim.tooLarge
		}
		r, openErr := f.Open()
		if openErr != nil {
			return 0, 0, lim.invalid.WithReason(fmt.Sprintf("the zip's %q does not read: %v", f.Name, openErr))
		}
		n, writeErr := writeFile(r, filepath.Join(dir, filepath.FromSlash(name)), f.Mode(), f.Name, lim.bytes-total, lim)
		_ = r.Close()
		if writeErr != nil {
			return 0, 0, writeErr
		}
		total += n
	}
	return count, total, nil
}

// writeFile writes r to a new file to, executable when mode is, refusing
// it past room bytes; name is how errors call it.
func writeFile(r io.Reader, to string, mode fs.FileMode, name string, room int64, lim unpackLimits) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return 0, lim.invalid.WithReason(fmt.Sprintf("%q is inside a path that is a file", name))
	}
	perm := fs.FileMode(0o600)
	if mode&0o111 != 0 {
		perm = 0o700
	}
	w, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, lim.invalid.WithReason(fmt.Sprintf("%q is there twice, or as a file and a folder", name))
	}
	n, err := io.Copy(w, io.LimitReader(r, room+1))
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	switch {
	case n > room:
		return 0, lim.tooLarge
	case err != nil && lim.broken != nil:
		return 0, lim.broken(err)
	case err != nil:
		return 0, lim.invalid.WithReason(fmt.Sprintf("%q does not read: %v", name, err)).WithCause(err)
	}
	return n, nil
}

// oneFolder is dir's one entry when that is a folder.
func oneFolder(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		return "", false
	}
	return filepath.Join(dir, entries[0].Name()), true
}
