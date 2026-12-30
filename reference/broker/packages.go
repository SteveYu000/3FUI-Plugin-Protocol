package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const maxFile int64 = 256 << 20
const maxTotal int64 = 512 << 20

type Install struct {
	ID       string   `json:"id"`
	Version  string   `json:"version"`
	Digest   string   `json:"digest"`
	Enabled  bool     `json:"enabled"`
	Policy   *Policy  `json:"override,omitempty"`
	Previous *Install `json:"previous,omitempty"`
}
type Index map[string]*Install
type Package struct {
	Manifest Manifest `json:"manifest"`
	Digest   string   `json:"digest"`
	Root     string   `json:"-"`
	Policy   Policy   `json:"policy"`
}

func writeJSON(path string, v any) error {
	data, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	dir := filepath.Dir(path)
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, ".pending-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(append(data, '\n'))
	if e == nil {
		e = f.Sync()
	}
	cerr := f.Close()
	if e != nil {
		return e
	}
	if cerr != nil {
		return cerr
	}
	return os.Rename(f.Name(), path)
}
func registry(root string) (Index, error) {
	idx := Index{}
	data, e := os.ReadFile(filepath.Join(root, "installed.json"))
	if os.IsNotExist(e) {
		return idx, nil
	}
	if e != nil {
		return nil, e
	}
	if err := json.Unmarshal(data, &idx); err != nil || idx == nil {
		return nil, errors.New("invalid registry")
	}
	for id, it := range idx {
		if !okPath(id) || !pkgID.MatchString(id) || it == nil || it.ID != id || !digestValid(it.Digest) || !semver.MatchString(it.Version) {
			return nil, errors.New("invalid installation record")
		}
	}
	return idx, nil
}
func saveIndex(root string, i Index) error {
	return writeJSON(filepath.Join(root, "installed.json"), i)
}
func digestValid(s string) bool { v, e := hex.DecodeString(s); return e == nil && len(v) == 32 }

// The full content digest already covers plugin.json including its ID.
// Avoid repeating the ID on disk: self-contained runtimes can reject long
// image paths even when Windows itself launched the executable successfully.
func installDir(root, digest string) string { return filepath.Join(root, "packages", digest) }
func pathDir(dir string) error {
	st, e := os.Lstat(dir)
	if e != nil {
		return e
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe directory")
	}
	return nil
}
func enumerate(dir string) ([]string, error) {
	if err := pathDir(dir); err != nil {
		return nil, err
	}
	var names []string
	var size int64
	seen := map[string]bool{}
	e := filepath.WalkDir(dir, func(name string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		key := strings.ToLower(rel)
		if !okPath(rel) || seen[key] || d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("not a plain package path: %s", rel)
		}
		seen[key] = true
		if len(seen) > 4096 {
			return errors.New("too many entries")
		}
		if d.IsDir() {
			return nil
		}
		st, err := d.Info()
		if err != nil || !st.Mode().IsRegular() {
			return errors.New("unexpected file type")
		}
		size += st.Size()
		if st.Size() > maxFile || size > maxTotal {
			return errors.New("package too large")
		}
		names = append(names, rel)
		return nil
	})
	sort.Strings(names)
	return names, e
}
func readPackage(dir string) (Manifest, string, error) {
	var m Manifest
	names, err := enumerate(dir)
	if err != nil {
		return m, "", err
	}
	if !slices.Contains(names, "plugin.json") {
		return m, "", errors.New("missing plugin.json at package root")
	}
	digest := sha256.New()
	for _, name := range names {
		file, err := os.Open(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return m, "", err
		}
		h := sha256.New()
		if name == "plugin.json" {
			var b []byte
			b, err = io.ReadAll(io.LimitReader(file, 1<<20+1))
			if err == nil {
				m, err = decodeManifest(b)
			}
			h.Write(b)
		} else {
			_, err = io.Copy(h, file)
		}
		file.Close()
		if err != nil {
			return m, "", err
		}
		fmt.Fprintf(digest, "%s%c%x\n", name, 0, h.Sum(nil))
	}
	targets := []string{m.Entry.Module}
	if m.Entry.Type == "process" {
		targets = nil
		for _, rel := range m.Entry.Programs {
			targets = append(targets, rel)
		}
	}
	for _, target := range targets {
		if target == "" || !slices.Contains(names, target) {
			return m, "", errors.New("declared executable or module missing: " + target)
		}
	}
	return m, hex.EncodeToString(digest.Sum(nil)), nil
}
func packPackage(dir, out string) error {
	if !strings.HasSuffix(strings.ToLower(out), ".3fuipkg") {
		return errors.New("expected .3fuipkg output")
	}
	m, _, err := readPackage(dir)
	if err != nil {
		return err
	}
	src, _ := filepath.Abs(dir)
	dst, _ := filepath.Abs(out)
	if rel, _ := filepath.Rel(src, dst); rel != "" && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return errors.New("destination must be outside package")
	}
	names, err := enumerate(dir)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	success := false
	defer func() {
		f.Close()
		if !success {
			os.Remove(out)
		}
	}()
	z := zip.NewWriter(f)
	for _, rel := range names {
		h := &zip.FileHeader{Name: rel, Method: zip.Deflate}
		h.SetMode(0644)
		for _, program := range m.Entry.Programs {
			if rel == program {
				h.SetMode(0755)
			}
		}
		stream, e := z.CreateHeader(h)
		if e != nil {
			return e
		}
		file, e := os.Open(filepath.Join(dir, rel))
		if e != nil {
			return e
		}
		_, e = io.Copy(stream, file)
		file.Close()
		if e != nil {
			return e
		}
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	success = true
	return nil
}
func extract(file, tmp string) error {
	st, e := os.Stat(file)
	if e != nil {
		return e
	}
	if st.Size() > maxTotal+(16<<20) || !strings.HasSuffix(strings.ToLower(file), ".3fuipkg") {
		return errors.New("invalid archive")
	}
	z, e := zip.OpenReader(file)
	if e != nil {
		return e
	}
	defer z.Close()
	if len(z.File) > 4096 {
		return errors.New("too many entries")
	}
	seen := map[string]bool{}
	remaining := maxTotal
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		key := strings.ToLower(name)
		if !okPath(name) || seen[key] || f.Mode()&os.ModeSymlink != 0 || (!f.Mode().IsRegular() && !f.FileInfo().IsDir()) {
			return errors.New("disallowed archive entry")
		}
		seen[key] = true
		if f.FileInfo().IsDir() {
			continue
		}
		if f.UncompressedSize64 > uint64(maxFile) || f.UncompressedSize64 > uint64(remaining) {
			return errors.New("archive expansion limit")
		}
		dest := filepath.Join(tmp, filepath.FromSlash(name))
		if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
			return e
		}
		out, e := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if e != nil {
			return e
		}
		r, e := f.Open()
		if e != nil {
			out.Close()
			return e
		}
		n, e := io.Copy(out, io.LimitReader(r, int64(f.UncompressedSize64)+1))
		r.Close()
		err := out.Close()
		if e != nil {
			return fmt.Errorf("extract %s: %w", name, e)
		}
		if err != nil {
			return fmt.Errorf("close %s: %w", name, err)
		}
		if uint64(n) != f.UncompressedSize64 {
			return fmt.Errorf("unexpected size of %s", name)
		}
		remaining -= n
	}
	return nil
}
func scanArchive(root, file string, commit bool) (Object, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	tmp, e := os.MkdirTemp(root, ".incoming-")
	if e != nil {
		return nil, e
	}
	defer os.RemoveAll(tmp)
	if e = extract(file, tmp); e != nil {
		return nil, e
	}
	m, digest, e := readPackage(tmp)
	if e != nil {
		return nil, e
	}
	target, e := m.SelectEntry()
	if e != nil {
		return nil, e
	}
	if m.Entry.Type == "process" {
		if e = os.Chmod(filepath.Join(tmp, target), 0700); e != nil {
			return nil, e
		}
	}
	if _, e = regular(tmp, target, m.Entry.Type == "process"); e != nil {
		return nil, e
	}
	result := Object{"id": m.ID, "name": m.Name, "version": m.Version, "protocol": m.Protocol(), "platform": platform(), "target": target, "digest": digest, "permissions": m.Permissions, "entry": m.Entry, "activation": m.Activation, "isolation": m.Isolation}
	if platform() == "win-x64" && m.Entry.Type == "process" && len([]rune(filepath.Join(installDir(root, digest), target))) >= 260 {
		result["warning"] = "Long image path. Some self-contained programs require a shorter plugin store."
	}
	if !commit {
		return result, nil
	}
	idx, e := registry(root)
	if e != nil {
		return nil, e
	}
	old := idx[m.ID]
	if old != nil && old.Digest == digest {
		if _, e = installed(root, old); e != nil {
			return nil, e
		}
		result["enabled"] = old.Enabled
		return result, nil
	}
	dst := installDir(root, digest)
	dir := filepath.Dir(dst)
	if e = os.Mkdir(dir, 0700); e != nil && !os.IsExist(e) {
		return nil, e
	}
	if e = pathDir(dir); e != nil {
		return nil, e
	}
	if _, e = os.Lstat(dst); os.IsNotExist(e) {
		if e = os.Rename(tmp, dst); e != nil {
			return nil, e
		}
	} else if _, d, e := readPackage(dst); e != nil || d != digest {
		return nil, errors.New("existing package was changed")
	}
	var obsolete *Install
	if old != nil {
		obsolete = old.Previous
		old.Previous = nil
		old.Enabled = false
	}
	idx[m.ID] = &Install{ID: m.ID, Version: m.Version, Digest: digest, Previous: old}
	if e = saveIndex(root, idx); e != nil {
		return nil, e
	}
	result["enabled"] = false
	// Only prune an older verified release after the new index is committed.
	if obsolete != nil && obsolete.ID == m.ID && obsolete.Digest != digest && obsolete.Digest != old.Digest {
		if _, err := installed(root, obsolete); err == nil {
			if err = os.RemoveAll(installDir(root, obsolete.Digest)); err != nil {
				result["cleanupWarning"] = err.Error()
			}
		} else {
			result["cleanupWarning"] = "previous package changed; retained"
		}
	}
	return result, nil
}
func installed(root string, it *Install) (*Package, error) {
	if it == nil || !pkgID.MatchString(it.ID) || !okPath(it.ID) || !digestValid(it.Digest) {
		return nil, errors.New("bad package identity")
	}
	path := installDir(root, it.Digest)
	for _, p := range []string{filepath.Dir(path), path} {
		if e := pathDir(p); e != nil {
			return nil, e
		}
	}
	m, digest, e := readPackage(path)
	if e != nil {
		return nil, e
	}
	if digest != it.Digest || m.ID != it.ID || m.Version != it.Version {
		return nil, errors.New("package was modified; install and approve a verified copy")
	}
	policy := m.Isolation
	if it.Policy != nil {
		policy = *it.Policy
	}
	if !policy.Valid() || m.Entry.Type == "process" && policy.Mode != "auto" && policy.Mode != "dedicated" {
		return nil, errors.New("invalid execution policy")
	}
	return &Package{Manifest: m, Root: path, Digest: digest, Policy: policy}, nil
}
func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}
