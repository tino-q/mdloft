package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func draftServer(t *testing.T) *server {
	t.Helper()
	s := newServer(t.TempDir())
	s.draftingDir = t.TempDir()
	return s
}

func draftRequest(t *testing.T, s *server, method, path, hash, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://localhost:7645"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Origin", "http://localhost:7645")
	if method == "GET" && hash != "" {
		r.Header.Set("If-None-Match", `"`+hash+`"`)
	}
	if method == "PUT" && hash != "" {
		r.Header.Set("If-Match", `"`+hash+`"`)
	}
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	return w
}

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var result T
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func createDraft(t *testing.T, s *server) draftReceipt {
	t.Helper()
	w := draftRequest(t, s, "POST", "/drafts", "", `{"title":"Review reply","destination":"MR comment","message":"Original message\n"}`)
	assertStatus(t, w, http.StatusCreated)
	if strings.Contains(w.Body.String(), "Original message") || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("create must return a JSON receipt without the message: %s %v", w.Body.String(), w.Header())
	}
	return decodeJSON[draftReceipt](t, w)
}

func TestDraftConditionalReadsNoOpSavesAndPersistence(t *testing.T) {
	s := draftServer(t)
	created := createDraft(t, s)
	if len(created.Hash) != 64 || !strings.HasSuffix(created.Link, "/#!drafting/"+created.ID) {
		t.Fatalf("invalid receipt: %+v", created)
	}
	path := filepath.Join(s.draftingDir, created.ID+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("draft is not private: %v %v", info, err)
	}
	restarted := newServer(t.TempDir())
	restarted.draftingDir = s.draftingDir
	read := draftRequest(t, restarted, "GET", "/drafts/"+created.ID, "", "")
	assertStatus(t, read, http.StatusOK)
	data := decodeJSON[draftRead](t, read)
	if data.Message != "Original message" || data.Hash != created.Hash || read.Header().Get("ETag") != `"`+created.Hash+`"` {
		t.Fatalf("saved draft lost bytes or revision: %s", read.Body.String())
	}
	unchanged := draftRequest(t, s, "GET", "/drafts/"+created.ID, created.Hash, "")
	assertStatus(t, unchanged, http.StatusNotModified)
	if unchanged.Body.Len() != 0 {
		t.Fatal("unchanged reads must not return a message body")
	}
	noop := draftRequest(t, s, "PUT", "/drafts/"+created.ID, created.Hash, `{"message":"Original message\n"}`)
	assertStatus(t, noop, http.StatusOK)
	if decodeJSON[draftReceipt](t, noop).Hash != created.Hash {
		t.Fatal("a no-op write changed the revision")
	}
	listed := draftRequest(t, s, "GET", "/drafts", "", "")
	assertStatus(t, listed, http.StatusOK)
	after, err := os.Stat(path)
	if err != nil || !after.ModTime().Equal(info.ModTime()) {
		t.Fatalf("read, list, or no-op write touched the file: %v", err)
	}
	assertFile(t, path, string(before))
}

func TestDraftUpdatesRejectStaleAgentsAndKeepOneRecord(t *testing.T) {
	s := draftServer(t)
	created := createDraft(t, s)
	path := "/drafts/" + created.ID
	manual := draftRequest(t, s, "PUT", path, created.Hash, `{"message":"User saved edits"}`)
	assertStatus(t, manual, http.StatusOK)
	accepted := decodeJSON[draftReceipt](t, manual)
	if accepted.Hash == created.Hash || strings.Contains(manual.Body.String(), "User saved edits") {
		t.Fatal("update did not return a new content-free receipt")
	}
	stale := draftRequest(t, s, "PUT", path, created.Hash, `{"message":"stale agent overwrite"}`)
	assertStatus(t, stale, http.StatusConflict)
	read := draftRequest(t, s, "GET", path, created.Hash, "")
	assertStatus(t, read, http.StatusOK)
	latest := decodeJSON[draftRead](t, read)
	if latest.Message != "User saved edits" || latest.Hash != accepted.Hash {
		t.Fatalf("stale agent replaced saved edits: %+v", latest)
	}
	revised := draftRequest(t, s, "PUT", path, latest.Hash, `{"message":"User saved edits plus requested revision"}`)
	assertStatus(t, revised, http.StatusOK)
	rows := decodeJSON[[]map[string]any](t, draftRequest(t, s, "GET", "/drafts", "", ""))
	entries, err := os.ReadDir(s.draftingDir)
	if err != nil || len(entries) != 1 || len(rows) != 1 || rows[0]["id"] != created.ID || rows[0]["message"] != nil {
		t.Fatalf("revision created history or leaked message summaries: %v %v %v", entries, rows, err)
	}
}

func TestDraftConcurrentUpdatesUseOneAtomicHashCheck(t *testing.T) {
	s := draftServer(t)
	created := createDraft(t, s)
	statuses := make(chan int, 2)
	var group sync.WaitGroup
	for _, message := range []string{"First writer", "Second writer"} {
		group.Go(func() {
			body, _ := json.Marshal(map[string]string{"message": message})
			w := draftRequest(t, s, "PUT", "/drafts/"+created.ID, created.Hash, string(body))
			statuses <- w.Code
		})
	}
	group.Wait()
	close(statuses)
	counts := map[int]int{}
	for status := range statuses {
		counts[status]++
	}
	if !reflect.DeepEqual(counts, map[int]int{http.StatusOK: 1, http.StatusConflict: 1}) {
		t.Fatalf("concurrent writes did not compare under the same lock: %v", counts)
	}
}

func TestDraftListSortsUpdatedDescendingWithStableIDTieBreak(t *testing.T) {
	s := draftServer(t)
	for _, record := range []draft{
		{ID: "b", Title: "B", Updated: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "a", Title: "A", Updated: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{ID: "c", Title: "C", Updated: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)},
	} {
		data, _ := json.Marshal(record)
		writeFile(t, s.draftingDir, record.ID+".json", string(data))
	}
	rows := decodeJSON[[]draft](t, draftRequest(t, s, "GET", "/drafts", "", ""))
	if rows[0].ID != "c" || rows[1].ID != "a" || rows[2].ID != "b" {
		t.Fatalf("wrong initial order: %+v", rows)
	}
	read := decodeJSON[draftRead](t, draftRequest(t, s, "GET", "/drafts/b", "", ""))
	w := draftRequest(t, s, "PUT", "/drafts/b", read.Hash, `{"message":"user edit"}`)
	assertStatus(t, w, http.StatusOK)
	rows = decodeJSON[[]draft](t, draftRequest(t, s, "GET", "/drafts", "", ""))
	if rows[0].ID != "b" {
		t.Fatal("user edit did not move the draft to the top")
	}
}

func TestDraftWritesRequireOriginAndExpectedHash(t *testing.T) {
	s := draftServer(t)
	created := createDraft(t, s)
	for _, origin := range []string{"", "null", "http://evil.test", "https://localhost:7645"} {
		t.Run(origin, func(t *testing.T) {
			createdRequest := request(t, s, "POST", "/drafts", origin, `{"title":"Bad","message":"Bad"}`)
			assertStatus(t, createdRequest, http.StatusForbidden)
			updated := request(t, s, "PUT", "/drafts/"+created.ID, origin, `{"message":"Bad"}`)
			assertStatus(t, updated, http.StatusForbidden)
			deleted := request(t, s, "DELETE", "/skills?name=sample", origin, `{"confirm":"sample"}`)
			assertStatus(t, deleted, http.StatusForbidden)
		})
	}
	missing := draftRequest(t, s, "PUT", "/drafts/"+created.ID, "", `{"message":"Bad"}`)
	assertStatus(t, missing, http.StatusPreconditionRequired)
	read := decodeJSON[draftRead](t, draftRequest(t, s, "GET", "/drafts/"+created.ID, "", ""))
	if read.Hash != created.Hash {
		t.Fatal("rejected writes changed the draft")
	}
}

func TestDraftRoutesRejectUnsafeIDsAndSymlinks(t *testing.T) {
	s := draftServer(t)
	outside := t.TempDir()
	writeFile(t, outside, "private.json", `{"id":"link","title":"secret","updated":"2026-01-01T00:00:00Z"}`)
	if err := os.Symlink(filepath.Join(outside, "private.json"), filepath.Join(s.draftingDir, "link.json")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/drafts/link", "/drafts/bad.id", "/drafts/sub/id", "/raw?root=drafting&path=link.json"} {
		t.Run(path, func(t *testing.T) {
			w := draftRequest(t, s, "GET", path, "", "")
			if w.Code < 400 || strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("unsafe draft target accepted: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestDraftCLIUsesAPIAndNormalizesMessageFile(t *testing.T) {
	s := draftServer(t)
	api := httptest.NewServer(s.routes())
	defer api.Close()
	file := filepath.Join(t.TempDir(), "message.txt")
	if err := os.WriteFile(file, []byte("Exact bytes.\r\nSecond line.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := draftCommand([]string{"create", "--url", api.URL, "--title", "CLI draft", "--destination", "Slack DM", "--file", file}, &output); err != nil {
		t.Fatal(err)
	}
	var created draftReceipt
	if err := json.Unmarshal(output.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.Link, api.URL+"/#!drafting/") || strings.Contains(output.String(), "Exact bytes") {
		t.Fatalf("wrong CLI receipt: %s", output.String())
	}
	output.Reset()
	if err := draftCommand([]string{"read", created.ID, "--url", api.URL}, &output); err != nil {
		t.Fatal(err)
	}
	var read draftRead
	if err := json.Unmarshal(output.Bytes(), &read); err != nil || read.Message != "Exact bytes.\nSecond line." {
		t.Fatalf("CLI changed message bytes: %s, %v", output.String(), err)
	}
	output.Reset()
	if err := draftCommand([]string{"read", created.ID, "--if-changed", created.Hash, "--url", api.URL}, &output); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "Exact bytes") || !strings.Contains(output.String(), `"unchanged":true`) {
		t.Fatalf("conditional CLI read returned the message: %s", output.String())
	}
	if err := os.WriteFile(file, []byte("Revised bytes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := draftCommand([]string{"update", created.ID, "--expected-hash", created.Hash, "--file", file, "--url", api.URL}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"changed":true`) || !strings.Contains(output.String(), `"diff":`) || strings.Contains(output.String(), `"message":`) {
		t.Fatal("CLI update did not return a compact diff receipt")
	}
	output.Reset()
	if err := draftCommand([]string{"update", created.ID, "--expected-hash", created.Hash, "--file", file, "--url", api.URL}, &output); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("stale CLI update must report conflict: %v", err)
	}
	if err := draftCommand([]string{"list", "--url", api.URL}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "CLI draft") || strings.Contains(output.String(), "Revised bytes") {
		t.Fatalf("wrong CLI summary: %s", output.String())
	}
}

func TestDraftCLIRejectsRemoteOriginsAndMissingRevision(t *testing.T) {
	for _, args := range [][]string{
		{"list", "--url", "https://example.com"},
		{"list", "--url", "http://192.168.1.2"},
		{"list", "--url", "http://localhost/path"},
		{"list", "--url", "http://user@localhost"},
		{"read", "../id"},
		{"read", "id", "--if-changed", "bad-hash"},
		{"update", "id", "--file", "unused"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if err := draftCommand(args, io.Discard); err == nil {
				t.Fatal("unsafe or incomplete CLI command accepted")
			}
		})
	}
}

func TestDraftCLIRefusesRedirectsAndUntrustedTLS(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/drafts", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	if err := draftCommand([]string{"list", "--url", redirect.URL}, io.Discard); err == nil || !strings.Contains(err.Error(), "redirects are not allowed") {
		t.Fatalf("redirect was followed: %v", err)
	}
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("[]"))
	}))
	defer tls.Close()
	if err := draftCommand([]string{"list", "--url", tls.URL}, io.Discard); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("TLS verification was disabled: %v", err)
	}
}

func TestDraftAndSkillsRoutesKeepLoopbackGuard(t *testing.T) {
	s := draftServer(t)
	s.roots["skills"] = t.TempDir()
	for _, path := range []string{"/drafts", "/tree?root=skills", "/roots"} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://localhost:7645"+path, nil)
			r.RemoteAddr = "192.0.2.1:12345"
			w := httptest.NewRecorder()
			s.routes().ServeHTTP(w, r)
			assertStatus(t, w, http.StatusForbidden)
		})
	}
	roots := request(t, s, "GET", "/roots", "", "")
	assertStatus(t, roots, http.StatusOK)
	if got := decodeJSON[[]string](t, roots); !reflect.DeepEqual(got, []string{"work", "skills", "drafting"}) {
		t.Fatalf("wrong enabled sections: %v", got)
	}
}
