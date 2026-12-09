package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, s *server, method, target, origin, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://localhost:7645"+target, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	s.routes().ServeHTTP(w, r)
	return w
}

func assertStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("want status %d, got %d: %s", status, w.Code, w.Body.String())
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("file %s: got %q, error %v, want %q", path, data, err, want)
	}
}

func saveBody(t *testing.T, content, modified string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"content": content, "modified": modified})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRawSaveRejectsStaleVersion(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "note.md", "old")
	s := newServer(root)
	loaded := request(t, s, "GET", "/raw?path=note.md", "", "")
	assertStatus(t, loaded, http.StatusOK)
	version := loaded.Header().Get("X-Mod-Time")
	if version == "" {
		t.Fatal("raw read must return the loaded modified time")
	}
	writeFile(t, root, "note.md", "external")
	now := time.Now().Add(time.Second)
	if err := os.Chtimes(filepath.Join(root, "note.md"), now, now); err != nil {
		t.Fatal(err)
	}
	stale := request(t, s, "PUT", "/raw?path=note.md", "http://localhost:7645", saveBody(t, "overwrite", version))
	assertStatus(t, stale, http.StatusConflict)
	assertFile(t, filepath.Join(root, "note.md"), "external")
	fresh := request(t, s, "GET", "/raw?path=note.md", "", "")
	saved := request(t, s, "PUT", "/raw?path=note.md", "http://localhost:7645", saveBody(t, "saved", fresh.Header().Get("X-Mod-Time")))
	assertStatus(t, saved, http.StatusOK)
	assertFile(t, filepath.Join(root, "note.md"), "saved")
	var response map[string]string
	if err := json.Unmarshal(saved.Body.Bytes(), &response); err != nil || response["modified"] == "" {
		t.Fatalf("missing saved version: %s, %v", saved.Body.String(), err)
	}
}

func TestWritesRequireMatchingOrigin(t *testing.T) {
	for _, method := range []string{"PUT", "DELETE"} {
		for _, origin := range []string{"", "null", "https://evil.test", "http://localhost:9999", "http://localhost:7645.evil.test", "http://localhost:7645/path", "http://user@localhost:7645"} {
			t.Run(method+"/"+origin, func(t *testing.T) {
				root := t.TempDir()
				writeFile(t, root, "note.md", "keep")
				w := request(t, newServer(root), method, "/raw?path=note.md", origin, "{}")
				assertStatus(t, w, http.StatusForbidden)
				assertFile(t, filepath.Join(root, "note.md"), "keep")
			})
		}
	}
}

func TestRawRejectsPathEscape(t *testing.T) {
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		for _, path := range []string{"../outside.md", "/outside.md", "nested/../../outside.md", "link.md"} {
			t.Run(method+"/"+path, func(t *testing.T) {
				outside := t.TempDir()
				root := t.TempDir()
				writeFile(t, outside, "outside.md", "private")
				if err := os.Symlink(filepath.Join(outside, "outside.md"), filepath.Join(root, "link.md")); err != nil {
					t.Fatal(err)
				}
				w := request(t, newServer(root), method, "/raw?path="+url.QueryEscape(path), "http://localhost:7645", "{}")
				if w.Code < 400 {
					t.Fatalf("path escape accepted: %d %s", w.Code, w.Body.String())
				}
				assertFile(t, filepath.Join(outside, "outside.md"), "private")
			})
		}
	}
}

func TestWritesRejectNonMarkdown(t *testing.T) {
	for _, method := range []string{"PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "image.svg", "keep")
			w := request(t, newServer(root), method, "/raw?path=image.svg", "http://localhost:7645", "{}")
			assertStatus(t, w, http.StatusForbidden)
			assertFile(t, filepath.Join(root, "image.svg"), "keep")
		})
	}
}

func memoryServer(t *testing.T) (*server, string) {
	t.Helper()
	s := newServer(t.TempDir())
	root := t.TempDir()
	s.roots["memory"] = root
	s.backupDir = t.TempDir()
	return s, root
}

func TestMemoryDeleteBacksUpAndFixesIndex(t *testing.T) {
	s, root := memoryServer(t)
	writeFile(t, root, "note.md", "original memory")
	index := "# Memory\n\n- [Note](note.md) description\n- [Keep](keep.md) stays\n- [Other](note.md.bak) stays\n"
	writeFile(t, root, "MEMORY.md", index)
	w := request(t, s, "DELETE", "/raw?root=memory&path=note.md", "http://localhost:7645", "")
	assertStatus(t, w, http.StatusNoContent)
	if _, err := os.Stat(filepath.Join(root, "note.md")); !os.IsNotExist(err) {
		t.Fatalf("deleted file still exists: %v", err)
	}
	assertFile(t, filepath.Join(root, "MEMORY.md"), "# Memory\n\n- [Keep](keep.md) stays\n- [Other](note.md.bak) stays\n")
	backups, err := filepath.Glob(filepath.Join(s.backupDir, "memory", "*-note.md"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("want one backup, got %v: %v", backups, err)
	}
	assertFile(t, backups[0], "original memory")
	stamp := strings.TrimSuffix(filepath.Base(backups[0]), "-note.md")
	if _, err := time.Parse("20060102-150405", stamp); err != nil {
		t.Fatal(err)
	}
}

func TestWorkDeleteBacksUpWithoutChangingIndex(t *testing.T) {
	root := t.TempDir()
	s := newServer(root)
	s.backupDir = t.TempDir()
	writeFile(t, root, "note.md", "work doc")
	writeFile(t, root, "MEMORY.md", "- [Note](note.md)\n")
	w := request(t, s, "DELETE", "/raw?path=note.md", "http://localhost:7645", "")
	assertStatus(t, w, http.StatusNoContent)
	assertFile(t, filepath.Join(root, "MEMORY.md"), "- [Note](note.md)\n")
	backups, err := filepath.Glob(filepath.Join(s.backupDir, "work", "*-note.md"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("want one work backup, got %v: %v", backups, err)
	}
	assertFile(t, backups[0], "work doc")
}

func TestMemoryIndexCannotBeDeletedThroughAlias(t *testing.T) {
	for _, path := range []string{"MEMORY.md", "alias.md"} {
		t.Run(path, func(t *testing.T) {
			s, root := memoryServer(t)
			writeFile(t, root, "MEMORY.md", "keep index")
			if err := os.Symlink("MEMORY.md", filepath.Join(root, "alias.md")); err != nil {
				t.Fatal(err)
			}
			w := request(t, s, "DELETE", "/raw?root=memory&path="+path, "http://localhost:7645", "")
			assertStatus(t, w, http.StatusForbidden)
			assertFile(t, filepath.Join(root, "MEMORY.md"), "keep index")
		})
	}
}

func TestDeleteKeepsFileWhenBackupFails(t *testing.T) {
	s, root := memoryServer(t)
	writeFile(t, root, "note.md", "keep memory")
	writeFile(t, root, "MEMORY.md", "- [Note](note.md)\n")
	writeFile(t, s.backupDir, "blocked", "file instead of directory")
	s.backupDir = filepath.Join(s.backupDir, "blocked")
	w := request(t, s, "DELETE", "/raw?root=memory&path=note.md", "http://localhost:7645", "")
	assertStatus(t, w, http.StatusInternalServerError)
	assertFile(t, filepath.Join(root, "note.md"), "keep memory")
	assertFile(t, filepath.Join(root, "MEMORY.md"), "- [Note](note.md)\n")
}

func TestMemoryTableReportsMetadataAndDrift(t *testing.T) {
	s, root := memoryServer(t)
	writeFile(t, s.roots["work"], "work.md", "must not appear in memories")
	writeFile(t, root, "linked.md", "---\nname: Linked memory\ndescription: \"A \\\"quoted\\\" description\"\nmetadata:\n  type: feedback\n  modified: yesterday\n---\nBody")
	writeFile(t, root, "unlinked.md", "---\nname: 'Unlinked memory'\ndescription: Plain description\nmetadata:\n  type: reference\n---\nBody")
	writeFile(t, root, "MEMORY.md", "# Memory\n- [Linked $x [a,b] note](linked.md)\n- [Missing](missing.md)\n- [Missing again](missing.md)\n- [Web](https://example.test/external.md)\n")
	w := request(t, s, "GET", "/memories", "", "")
	assertStatus(t, w, http.StatusOK)
	var got struct {
		Files []struct {
			Path, Name, Description, Type, Modified string
		}
		Unlinked, Missing []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != 2 || got.Files[0].Path != "linked.md" || got.Files[0].Name != "Linked memory" || got.Files[0].Description != "A \"quoted\" description" || got.Files[0].Type != "feedback" || got.Files[1].Type != "reference" {
		t.Fatalf("wrong memory table: %+v", got.Files)
	}
	if _, err := time.Parse(time.RFC3339Nano, got.Files[0].Modified); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Unlinked, []string{"unlinked.md"}) || !reflect.DeepEqual(got.Missing, []string{"missing.md"}) {
		t.Fatalf("wrong drift: unlinked=%v missing=%v", got.Unlinked, got.Missing)
	}
}

func TestNamedRootsKeepWorkDefaultAndScopeSearch(t *testing.T) {
	s, memory := memoryServer(t)
	writeFile(t, s.roots["work"], "same.md", "work needle")
	writeFile(t, memory, "same.md", "memory needle")
	work := request(t, s, "GET", "/raw?path=same.md", "", "")
	assertStatus(t, work, http.StatusOK)
	if work.Body.String() != "work needle" {
		t.Fatalf("default root changed: %s", work.Body.String())
	}
	mem := request(t, s, "GET", "/raw?root=memory&path=same.md", "", "")
	assertStatus(t, mem, http.StatusOK)
	if mem.Body.String() != "memory needle" {
		t.Fatalf("wrong memory root: %s", mem.Body.String())
	}
	results := request(t, s, "GET", "/search?root=memory&q=needle", "", "")
	assertStatus(t, results, http.StatusOK)
	if !strings.Contains(results.Body.String(), "memory needle") || strings.Contains(results.Body.String(), "work needle") {
		t.Fatalf("search mixed roots: %s", results.Body.String())
	}
	unknown := request(t, s, "GET", "/raw?root=unknown&path=same.md", "", "")
	assertStatus(t, unknown, http.StatusBadRequest)
}

func TestResolveStaysInsideRoot(t *testing.T) {
	root := t.TempDir()
	cases := []string{"a.md", "sub/b.md", "../escape.md", "../../etc/passwd", "sub/../../escape.md", "/abs.md"}
	for _, rel := range cases {
		p, err := resolve(root, rel)
		if err != nil {
			continue
		}
		if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
			t.Errorf("resolve(%q) = %q escapes root %q", rel, p, root)
		}
	}
	if _, err := resolve(root, ""); err == nil {
		t.Error("resolve(\"\") should fail")
	}
}

func TestBuildTreeFiltersAndPrunes(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "top.md", "# top")
	writeFile(t, root, "a/note.md", "note")
	writeFile(t, root, "a/.hidden.md", "hidden")
	writeFile(t, root, "a/data.txt", "not markdown")
	writeFile(t, root, "b/only.txt", "no markdown here")
	if err := os.MkdirAll(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	tree := buildTree(root, "")
	if tree == nil {
		t.Fatal("nil tree")
	}
	got := map[string]bool{}
	for _, c := range tree.Children {
		got[c.Path] = c.Dir
	}
	if len(tree.Children) != 2 {
		t.Fatalf("want 2 children (a, top.md), got %d: %v", len(tree.Children), got)
	}
	if dir, ok := got["a"]; !ok || !dir {
		t.Errorf("missing dir 'a': %v", got)
	}
	if _, ok := got["top.md"]; !ok {
		t.Errorf("missing file 'top.md': %v", got)
	}

	var a *node
	for _, c := range tree.Children {
		if c.Path == "a" {
			a = c
		}
	}
	if a == nil || len(a.Children) != 1 || a.Children[0].Path != "a/note.md" {
		t.Errorf("dir 'a' should contain only a/note.md, got %+v", a)
	}
}

func TestSearchRanksNamesBeforeContent(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "ABC-123/ABC-123.md", "ticket notes")
	writeFile(t, root, "other/notes.md", "mentions abc-123 in the body\nsecond line")
	writeFile(t, root, "other/unrelated.md", "nothing here")

	results := search(root, "abc-123")

	if len(results) != 3 {
		t.Fatalf("want 3 results (dir, file, content), got %d: %+v", len(results), results)
	}
	if results[0].Match != "name" || results[1].Match != "name" {
		t.Errorf("name matches should rank first: %+v", results)
	}
	last := results[2]
	if last.Match != "content" || last.Path != "other/notes.md" || last.Line != 1 {
		t.Errorf("unexpected content match: %+v", last)
	}
	if !strings.Contains(last.Snippet, "mentions abc-123") {
		t.Errorf("snippet should contain the matching line: %q", last.Snippet)
	}

	if got := search(root, ""); got != nil {
		t.Errorf("empty query should return nil, got %+v", got)
	}
}

func TestSearchSkipsHiddenAndNonMarkdown(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".secret/match.md", "needle")
	writeFile(t, root, "data/needle.txt", "needle")
	writeFile(t, root, "doc.md", "needle")

	results := search(root, "needle")
	if len(results) != 1 || results[0].Path != "doc.md" {
		t.Errorf("want only doc.md, got %+v", results)
	}
}

func TestCanonicalHostRedirect(t *testing.T) {
	s := newServer(t.TempDir())
	s.canonicalHost = "mdloft.test"
	h := s.routes()
	for _, tc := range []struct{ method, path, host, want string }{
		{"GET", "/", "old.test", "http://mdloft.test/"},
		{"GET", "/?x=1", "old.test:8443", "http://mdloft.test:8443/?x=1"},
		{"GET", "/tree?root=work", "old.test", ""},
		{"GET", "/drafts", "old.test", ""},
		{"POST", "/", "old.test", ""},
		{"GET", "/", "mdloft.test", ""},
		{"GET", "/", "localhost:7645", ""},
		{"GET", "/", "127.0.0.1:7645", ""},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = tc.host
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Location"); got != tc.want || (tc.want != "" && w.Code != http.StatusMovedPermanently) {
			t.Fatalf("%s %s %s: code %d, location %q, want %q", tc.method, tc.path, tc.host, w.Code, got, tc.want)
		}
	}
}
