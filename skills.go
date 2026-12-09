package main

import (
	"archive/tar"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

func skillChildren(root, rel string) (*node, error) {
	if rel == "" {
		rel = "."
	}
	if _, err := resolve(root, rel); err != nil {
		return nil, err
	}
	files, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	dir, err := files.Open(rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	n := &node{Name: filepath.Base(rel), Path: rel, Dir: true, Children: []*node{}}
	for _, entry := range entries {
		path := filepath.ToSlash(filepath.Join(rel, entry.Name()))
		info, err := files.Stat(path)
		child := &node{Name: entry.Name(), Path: path, Blocked: err != nil}
		if err == nil {
			child.Dir = info.IsDir()
			child.Blocked = !child.Dir && !info.Mode().IsRegular()
		}
		n.Children = append(n.Children, child)
	}
	sort.Slice(n.Children, func(i, j int) bool {
		a, b := n.Children[i], n.Children[j]
		if a.Dir != b.Dir {
			return a.Dir
		}
		return a.Name < b.Name
	})
	return n, nil
}

// Only inspect immediate entries. Never walk Skills dependencies for live reload.
func shallowSnapshot(root string) string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	var snapshot strings.Builder
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil {
			fmt.Fprintf(&snapshot, "\n%s/%s:%d:%d", root, entry.Name(), info.ModTime().UnixNano(), info.Size())
		}
	}
	return snapshot.String()
}

func textFile(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for _, b := range data {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' {
			return false
		}
	}
	return true
}

func (s *server) handleDeleteSkill(w http.ResponseWriter, r *http.Request) {
	if !matchingOrigin(r) {
		http.Error(w, "matching Origin required", http.StatusForbidden)
		return
	}
	root, ok := s.roots["skills"]
	if !ok {
		http.NotFound(w, r)
		return
	}
	name := r.URL.Query().Get("name")
	var body struct {
		Confirm string `json:"confirm"`
	}
	if !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name || json.NewDecoder(r.Body).Decode(&body) != nil || body.Confirm != name {
		http.Error(w, "confirm a top-level skill folder by name", http.StatusBadRequest)
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	files, err := os.OpenRoot(root)
	if err != nil {
		http.Error(w, "Skills root unavailable", http.StatusInternalServerError)
		return
	}
	defer files.Close()
	info, err := files.Lstat(name)
	if err != nil || !info.IsDir() {
		http.Error(w, "not a top-level skill folder", http.StatusBadRequest)
		return
	}
	backup, err := s.backupSkill(files, root, name)
	if err != nil {
		http.Error(w, "backup failed; skill kept: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := files.RemoveAll(name); err != nil {
		http.Error(w, "removal failed; backup: "+backup, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"backup": backup})
}

func (s *server) backupSkill(files *os.Root, root, name string) (string, error) {
	dir := filepath.Join(s.backupDir, "skills")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	realDir, err := configuredDirectory(dir)
	if err != nil {
		return "", err
	}
	realRoot, err := configuredDirectory(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, realDir)
	if err != nil || rel == "." || filepath.IsLocal(rel) {
		return "", errors.New("backup directory must be outside Skills")
	}
	path := filepath.Join(realDir, time.Now().Format("20060102-150405")+"-"+rand.Text()+"-"+name+".tar")
	f, err := os.OpenFile(path+".partial", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer os.Remove(path + ".partial")
	archive := tar.NewWriter(f)
	walkErr := fs.WalkDir(files.FS(), name, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := files.Lstat(path)
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, err = files.Readlink(path)
			if err != nil {
				return err
			}
		}
		if !info.IsDir() && !info.Mode().IsRegular() && link == "" {
			return fmt.Errorf("unsupported backup entry: %s", path)
		}
		header, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(path)
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		source, err := files.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(archive, source)
		return errors.Join(copyErr, source.Close())
	})
	err = errors.Join(walkErr, archive.Close(), f.Sync(), f.Close())
	if err != nil {
		return "", err
	}
	if err := os.Rename(path+".partial", path); err != nil {
		return "", err
	}
	return path, nil
}
