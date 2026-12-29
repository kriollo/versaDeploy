package monitor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxEdit   = 1 << 20   // a file the editor opens
	maxUpload = 200 << 20 // bytes
)

// Entry is one line of the file browser.
type Entry struct {
	Name  string    `json:"name"`
	Dir   bool      `json:"dir"`
	Link  string    `json:"link,omitempty"`
	Size  int64     `json:"size"`
	Mode  string    `json:"mode"`
	MTime time.Time `json:"mtime"`
}

// File is a text file open in the editor. SHA detects somebody else's change on save.
type File struct {
	Content string `json:"content"`
	SHA     string `json:"sha"`
	Real    string `json:"real,omitempty"` // where the links lead, inside the project
}

// opError is a failure the dashboard translates by its code.
type opError struct{ code, detail string }

func (e *opError) Error() string {
	if e.detail == "" {
		return e.code
	}
	return e.code + ": " + e.detail
}

// FileOp runs one operation of the project browser on rel, inside root. The collector runs
// it as the project's deploy_user (`versa agent file`), never as root: what that user can't
// touch over SSH, the dashboard can't either.
func FileOp(op, root, rel, arg string, in io.Reader, out io.Writer) error {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fileError(err)
	}
	full := filepath.Join(root, filepath.FromSlash(path.Clean("/"+rel)))
	inside := func(p string) bool { return p == root || strings.HasPrefix(p, root+string(filepath.Separator)) }
	if op == "upload" || op == "delete" { // the entry itself: only its folder may be a link
		dir, err := filepath.EvalSymlinks(filepath.Dir(full))
		if err != nil {
			return fileError(err)
		}
		if full == root || !inside(dir) {
			return &opError{code: "outside"}
		}
		full = filepath.Join(dir, filepath.Base(full))
		if op == "delete" {
			return deleteFile(full)
		}
		return upload(full, arg == "overwrite", in)
	}
	if full, err = filepath.EvalSymlinks(full); err != nil {
		return fileError(err)
	}
	if !inside(full) {
		return &opError{code: "outside"}
	}
	switch op {
	case "list":
		return listDir(full, out)
	case "download":
		f := openRegular(full)
		if f == nil {
			return &opError{code: "denied"}
		}
		defer f.Close()
		_, err := io.Copy(out, f)
		return err
	case "read":
		data, err := readText(full)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(File{string(data), shaOf(data), strings.TrimPrefix(full, root+string(filepath.Separator))})
	case "write":
		data, err := io.ReadAll(io.LimitReader(in, maxEdit+1)) // first: it can be slow
		if err != nil {
			return err
		}
		if len(data) > maxEdit {
			return &opError{code: "too_large"}
		}
		old, err := readText(full)
		if err != nil {
			return err
		}
		if shaOf(old) != arg {
			return &opError{code: "changed"}
		}
		if err := save(full, data); err != nil {
			return fileError(err)
		}
		return json.NewEncoder(out).Encode(File{SHA: shaOf(data)})
	}
	return &opError{code: "unknown"}
}

func fileError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return &opError{code: "missing"}
	case errors.Is(err, fs.ErrPermission):
		return &opError{code: "denied"}
	case errors.Is(err, fs.ErrExist):
		return &opError{code: "exists"}
	}
	return err
}

func shaOf(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func listDir(dir string, out io.Writer) error {
	ds, err := os.ReadDir(dir)
	if err != nil {
		return fileError(err)
	}
	if len(ds) > 5000 {
		ds = ds[:5000]
	}
	list := make([]Entry, 0, len(ds))
	for _, d := range ds {
		fi, err := d.Info()
		if err != nil {
			continue // deleted meanwhile
		}
		e := Entry{Name: d.Name(), Dir: d.IsDir(), Size: fi.Size(), Mode: fi.Mode().Perm().String(), MTime: fi.ModTime()}
		if fi.Mode()&fs.ModeSymlink != 0 {
			p := filepath.Join(dir, d.Name())
			e.Link, _ = os.Readlink(p)
			if to, err := os.Stat(p); err == nil {
				e.Dir, e.Size = to.IsDir(), to.Size()
			}
		}
		list = append(list, e)
	}
	return json.NewEncoder(out).Encode(list)
}

func readText(file string) ([]byte, error) {
	fi, err := os.Stat(file)
	switch {
	case err != nil:
		return nil, fileError(err)
	case !fi.Mode().IsRegular():
		return nil, &opError{code: "not_file"}
	case fi.Size() > maxEdit:
		return nil, &opError{code: "too_large"}
	}
	data, err := os.ReadFile(file) //nolint:gosec // checked by FileOp, as the project's user
	if err != nil {
		return nil, fileError(err)
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, &opError{code: "binary"}
	}
	return data, nil
}

// save replaces the file at once, so a full disk never leaves half of it. Someone else's
// file (shared by group) is written in place: replacing it would change its owner.
func save(file string, data []byte) error {
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	if uid, ok := ownerOf(fi); ok && uid == os.Getuid() {
		err := replace(file, bytes.NewReader(data), fi)
		if !errors.Is(err, fs.ErrPermission) { // a folder we can't write in
			return err
		}
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_TRUNC, 0) //nolint:gosec // checked by FileOp
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// replace writes next to file and renames. old gives the mode and group to keep.
func replace(file string, r io.Reader, old fs.FileInfo) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), ".versa-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	n, err := io.Copy(tmp, io.LimitReader(r, maxUpload+1))
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if n > maxUpload {
		return &opError{code: "too_large"}
	}
	mode := fs.FileMode(0664) // as the releases: the web server is in the group
	if strings.HasPrefix(filepath.Base(file), ".env") {
		mode = 0640
	}
	if old != nil {
		mode = old.Mode().Perm()
		keepGroup(tmp.Name(), old)
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func upload(file string, overwrite bool, in io.Reader) error {
	fi, err := os.Lstat(file)
	switch {
	case err == nil && !fi.Mode().IsRegular():
		return &opError{code: "not_file"}
	case err == nil && !overwrite:
		return &opError{code: "exists"}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fileError(err)
	case err != nil:
		fi = nil
	}
	return fileError(replace(file, in, fi))
}

func deleteFile(file string) error {
	fi, err := os.Lstat(file)
	if err != nil {
		return fileError(err)
	}
	if !fi.Mode().IsRegular() { // `current`, the links to shared/, whole folders
		return &opError{code: "not_file"}
	}
	return fileError(os.Remove(file))
}

// errorCode splits what FileOp's process printed ("code: detail").
func errorCode(out string) *opError {
	line := strings.TrimSpace(out)
	if i := strings.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	code, detail, _ := strings.Cut(line, ": ")
	for _, k := range []string{"outside", "denied", "missing", "exists", "changed", "too_large", "binary", "not_file", "unknown"} {
		if code == k {
			return &opError{code, detail}
		}
	}
	return &opError{"failed", fmt.Sprintf("%.300s", line)}
}
