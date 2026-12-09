package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func matchingOrigin(r *http.Request) bool {
	origin, err := url.Parse(r.Header.Get("Origin"))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return err == nil && origin.Scheme == scheme && origin.Host == r.Host && origin.User == nil && origin.Path == "" && origin.RawQuery == "" && origin.Fragment == ""
}

func (s *server) handleRaw(w http.ResponseWriter, r *http.Request) {
	writing := r.Method == http.MethodPut || r.Method == http.MethodDelete
	if writing {
		if !matchingOrigin(r) {
			http.Error(w, "matching Origin required", http.StatusForbidden)
			return
		}
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, PUT, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, root, err := s.requestRoot(r)
	rel := r.URL.Query().Get("path")
	if r.URL.Query().Get("root") == "prompts" {
		name = "prompts"
		if r.Method == http.MethodDelete {
			http.Error(w, "prompt deletion is unavailable", http.StatusForbidden)
			return
		}
		root, rel, err = s.promptFile(rel)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := resolve(root, rel); err != nil {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	if name == "skills" && r.Method == http.MethodDelete {
		http.Error(w, "use the separate whole-skill delete action", http.StatusForbidden)
		return
	}
	if writing && name != "skills" && name != "prompts" && !isMarkdown(rel) {
		http.Error(w, "only markdown files can be changed", http.StatusForbidden)
		return
	}
	files, err := os.OpenRoot(root)
	if err != nil {
		http.Error(w, "root unavailable", http.StatusInternalServerError)
		return
	}
	defer files.Close()
	f, err := files.Open(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var skillData []byte
	if name == "skills" {
		skillData, err = io.ReadAll(f)
		if err != nil {
			http.Error(w, "could not read file", http.StatusInternalServerError)
			return
		}
		text := textFile(skillData)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Text-File", "false")
		w.Header().Set("Content-Type", "application/octet-stream")
		if text {
			w.Header().Set("X-Text-File", "true")
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		if !text || r.URL.Query().Has("download") {
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filepath.Base(rel)}))
		}
		if writing && !text {
			http.Error(w, "binary files are download-only", http.StatusForbidden)
			return
		}
	}
	if !writing {
		w.Header().Set("X-Mod-Time", fi.ModTime().Format(time.RFC3339Nano))
		if name == "skills" {
			http.ServeContent(w, r, rel, fi.ModTime(), bytes.NewReader(skillData))
		} else {
			http.ServeContent(w, r, rel, fi.ModTime(), f)
		}
		return
	}
	if r.Method == http.MethodDelete {
		index, _ := files.Stat("MEMORY.md")
		if strings.EqualFold(filepath.Base(rel), "MEMORY.md") || (index != nil && os.SameFile(fi, index)) {
			http.Error(w, "MEMORY.md cannot be deleted", http.StatusForbidden)
			return
		}
		data, err := io.ReadAll(f)
		if err == nil {
			err = s.deleteFile(files, name, rel, data)
		}
		if err != nil {
			http.Error(w, "delete failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body struct {
		Content  string `json:"content"`
		Modified string `json:"modified"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid save body", http.StatusBadRequest)
		return
	}
	if name == "skills" && !textFile([]byte(body.Content)) {
		http.Error(w, "only UTF-8 text can be saved", http.StatusBadRequest)
		return
	}
	current, err := files.Stat(rel)
	if err != nil || body.Modified != current.ModTime().Format(time.RFC3339Nano) {
		http.Error(w, "This file changed on disk. Reload before saving.", http.StatusConflict)
		return
	}
	if err := atomicWrite(files, rel, []byte(body.Content), current.Mode()); err != nil {
		http.Error(w, "save failed", http.StatusInternalServerError)
		return
	}
	saved, err := files.Stat(rel)
	if err != nil {
		http.Error(w, "could not read saved version", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"modified": saved.ModTime().Format(time.RFC3339Nano)})
}

func atomicWrite(root *os.Root, path string, data []byte, mode os.FileMode) error {
	tmp := filepath.Join(filepath.Dir(path), ".mdloft-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	modeErr := f.Chmod(mode.Perm())
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(modeErr, writeErr, syncErr, closeErr); err != nil {
		return err
	}
	return root.Rename(tmp, path)
}

func (s *server) deleteFile(files *os.Root, name, rel string, data []byte) error {
	var index []byte
	var indexInfo os.FileInfo
	if name == "memory" {
		var err error
		index, err = files.ReadFile("MEMORY.md")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			indexInfo, err = files.Stat("MEMORY.md")
			if err != nil {
				return err
			}
		}
	}
	dir := filepath.Join(s.backupDir, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	backupPath := filepath.Join(dir, time.Now().Format("20060102-150405")+"-"+filepath.Base(rel))
	backup, err := os.OpenFile(backupPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := backup.Write(data)
	closeErr := backup.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		os.Remove(backupPath)
		return err
	}
	updated := removeIndexLinks(string(index), filepath.ToSlash(filepath.Clean(rel)))
	indexChanged := indexInfo != nil && updated != string(index)
	if indexChanged {
		if err := atomicWrite(files, "MEMORY.md", []byte(updated), indexInfo.Mode()); err != nil {
			return err
		}
	}
	if err := files.Remove(rel); err != nil {
		if indexChanged {
			return errors.Join(err, atomicWrite(files, "MEMORY.md", index, indexInfo.Mode()))
		}
		return err
	}
	return nil
}
