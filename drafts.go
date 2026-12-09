package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

type draft struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Destination string    `json:"destination"`
	Message     string    `json:"message"`
	Updated     time.Time `json:"updated"`
}

type draftReceipt struct {
	ID   string `json:"id"`
	Hash string `json:"hash"`
	Link string `json:"link"`
}

type draftRead struct {
	draft
	Hash      string `json:"hash"`
	Link      string `json:"link"`
	Unchanged bool   `json:"unchanged"`
}

type draftInput struct {
	Title       *string `json:"title"`
	Destination *string `json:"destination"`
	Message     *string `json:"message"`
}

var draftIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

func validDraftID(id string) bool {
	return draftIDPattern.MatchString(id)
}

func validHash(hash string) bool {
	data, err := hex.DecodeString(hash)
	return err == nil && len(data) == sha256.Size
}

func draftHash(d draft) string {
	data, _ := json.Marshal(d)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func normalizeDraftMessage(message string) string {
	message = strings.ReplaceAll(message, "\r\n", "\n")
	message = strings.ReplaceAll(message, "\r", "\n")
	return strings.TrimRight(message, "\n")
}

func receipt(d draft) draftReceipt {
	return draftReceipt{ID: d.ID, Hash: draftHash(d), Link: "/#!drafting/" + d.ID}
}

func loadDraft(files *os.Root, id string) (draft, error) {
	var d draft
	info, err := files.Lstat(id + ".json")
	if err != nil {
		return d, err
	}
	if !info.Mode().IsRegular() {
		return d, errors.New("draft must be a regular file")
	}
	data, err := files.ReadFile(id + ".json")
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return d, err
	}
	if d.ID != id || d.Updated.IsZero() {
		return d, errors.New("invalid draft record")
	}
	return d, nil
}

func (s *server) draftFiles(w http.ResponseWriter, r *http.Request) *os.Root {
	if s.draftingDir == "" {
		http.NotFound(w, r)
		return nil
	}
	files, err := os.OpenRoot(s.draftingDir)
	if err != nil {
		http.Error(w, "Drafting storage unavailable", http.StatusInternalServerError)
		return nil
	}
	return files
}

func (s *server) handleDrafts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost {
		if !matchingOrigin(r) {
			http.Error(w, "matching Origin required", http.StatusForbidden)
			return
		}
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	}
	files := s.draftFiles(w, r)
	if files == nil {
		return
	}
	defer files.Close()
	if r.Method == http.MethodGet {
		s.listDrafts(w, files)
		return
	}
	var input draftInput
	if json.NewDecoder(r.Body).Decode(&input) != nil || input.Title == nil || strings.TrimSpace(*input.Title) == "" || input.Message == nil {
		http.Error(w, "title and message required", http.StatusBadRequest)
		return
	}
	d := draft{ID: rand.Text(), Title: *input.Title, Message: normalizeDraftMessage(*input.Message), Updated: time.Now().UTC()}
	if input.Destination != nil {
		d.Destination = *input.Destination
	}
	data, err := json.Marshal(d)
	if err == nil {
		err = atomicWrite(files, d.ID+".json", data, 0o600)
	}
	if err != nil {
		http.Error(w, "could not create draft", http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", `"`+draftHash(d)+`"`)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, receipt(d))
}

func (s *server) listDrafts(w http.ResponseWriter, files *os.Root) {
	dir, err := files.Open(".")
	if err != nil {
		http.Error(w, "could not list drafts", http.StatusInternalServerError)
		return
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		http.Error(w, "could not list drafts", http.StatusInternalServerError)
		return
	}
	type summary struct {
		ID          string    `json:"id"`
		Title       string    `json:"title"`
		Destination string    `json:"destination"`
		Updated     time.Time `json:"updated"`
	}
	rows := []summary{}
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".json")
		if strings.HasSuffix(entry.Name(), ".json") && validDraftID(id) {
			d, err := loadDraft(files, id)
			if err != nil {
				http.Error(w, "could not read draft: "+id, http.StatusInternalServerError)
				return
			}
			rows = append(rows, summary{d.ID, d.Title, d.Destination, d.Updated})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Updated.Equal(rows[j].Updated) {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].Updated.After(rows[j].Updated)
	})
	writeJSON(w, rows)
}

func (s *server) handleDraft(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/drafts/")
	if !validDraftID(id) {
		http.Error(w, "invalid draft ID", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		w.Header().Set("Allow", "GET, PUT")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPut {
		if !matchingOrigin(r) {
			http.Error(w, "matching Origin required", http.StatusForbidden)
			return
		}
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	}
	files := s.draftFiles(w, r)
	if files == nil {
		return
	}
	defer files.Close()
	d, err := loadDraft(files, id)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not read draft", http.StatusInternalServerError)
		return
	}
	hash := draftHash(d)
	w.Header().Set("ETag", `"`+hash+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet {
		if r.Header.Get("If-None-Match") == `"`+hash+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		writeJSON(w, draftRead{draft: d, Hash: hash, Link: receipt(d).Link})
		return
	}
	expected := r.Header.Get("If-Match")
	if expected == "" {
		http.Error(w, "expected hash required in If-Match", http.StatusPreconditionRequired)
		return
	}
	if expected != `"`+hash+`"` {
		http.Error(w, "Draft changed. Read the latest draft and revise again.", http.StatusConflict)
		return
	}
	var input draftInput
	if json.NewDecoder(r.Body).Decode(&input) != nil || input.Message == nil || (input.Title != nil && strings.TrimSpace(*input.Title) == "") {
		http.Error(w, "message required; title must not be empty", http.StatusBadRequest)
		return
	}
	updated := d
	updated.Message = normalizeDraftMessage(*input.Message)
	if input.Title != nil {
		updated.Title = *input.Title
	}
	if input.Destination != nil {
		updated.Destination = *input.Destination
	}
	if updated.Message != normalizeDraftMessage(d.Message) || updated.Title != d.Title || updated.Destination != d.Destination {
		updated.Updated = time.Now().UTC()
		data, err := json.Marshal(updated)
		if err == nil {
			err = atomicWrite(files, id+".json", data, 0o600)
		}
		if err != nil {
			http.Error(w, "could not save draft", http.StatusInternalServerError)
			return
		}
	} else {
		updated = d
	}
	w.Header().Set("ETag", `"`+draftHash(updated)+`"`)
	writeJSON(w, receipt(updated))
}
