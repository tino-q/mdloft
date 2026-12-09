package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

func promptServer(t *testing.T) *server {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "global/CLAUDE.md", "global")
	writeFile(t, root, "dev/CLAUDE.md", "workspace")
	writeFile(t, root, "dev/tools/nested/repo/.git/HEAD", "ref: refs/heads/main")
	writeFile(t, root, "dev/tools/nested/repo/CLAUDE.md", "repo")
	writeFile(t, root, "dev/tools/nested/repo/AGENTS.md", "agents")
	writeFile(t, root, "dev/tools/nested/repo/src/CLAUDE.md", "nested")
	s := newServer(root)
	s.promptGlobal = filepath.Join(root, "global/CLAUDE.md")
	s.promptDev = filepath.Join(root, "dev")
	return s
}

func promptLeaves(n *node) []string {
	if !n.Dir {
		return []string{n.Path}
	}
	var paths []string
	for _, child := range n.Children {
		paths = append(paths, promptLeaves(child)...)
	}
	sort.Strings(paths)
	return paths
}

func TestPromptsTreeDiscoversNestedReposAndInstructions(t *testing.T) {
	s := promptServer(t)
	writeFile(t, s.promptDev, "tools/nested/repo/node_modules/pkg/CLAUDE.md", "dependency")
	writeFile(t, s.promptDev, "tools/nested/repo/dist/AGENTS.md", "generated")
	writeFile(t, s.promptDev, "tools/nested/repo/.hidden/CLAUDE.md", "hidden")
	writeFile(t, s.promptDev, "repo-worktrees/branch/.git", "gitdir: elsewhere")
	writeFile(t, s.promptDev, "repo-worktrees/branch/CLAUDE.md", "duplicate")
	writeFile(t, s.promptDev, "other-checkout/.git", "gitdir: ../repo/.git/worktrees/other")
	writeFile(t, s.promptDev, "other-checkout/CLAUDE.md", "worktree")
	writeFile(t, s.promptDev, "notes/AGENTS.md", "outside a repo")
	w := request(t, s, "GET", "/tree?root=prompts", "", "")
	assertStatus(t, w, http.StatusOK)
	var tree node
	if err := json.Unmarshal(w.Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	want := []string{"Global/CLAUDE.md", "dev/CLAUDE.md", "dev/tools/nested/repo/AGENTS.md", "dev/tools/nested/repo/CLAUDE.md", "dev/tools/nested/repo/src/CLAUDE.md"}
	if got := promptLeaves(&tree); !reflect.DeepEqual(got, want) {
		t.Fatalf("prompt files: got %v, want %v", got, want)
	}
	writeFile(t, s.promptDev, "tools/nested/repo/new/AGENTS.md", "new")
	added := request(t, s, "GET", "/raw?root=prompts&path=dev/tools/nested/repo/new/AGENTS.md", "", "")
	assertStatus(t, added, http.StatusOK)
	if added.Body.String() != "new" {
		t.Fatalf("new prompt content: %q", added.Body.String())
	}
}

func TestPromptsRawAllowsOnlyDiscoveredFiles(t *testing.T) {
	for _, path := range []string{"dev/notes/CLAUDE.md", "dev/tools/nested/repo/secret.md", "dev/tools/nested/repo/node_modules/CLAUDE.md", "../global/CLAUDE.md", "dev/../global/CLAUDE.md"} {
		t.Run(path, func(t *testing.T) {
			s := promptServer(t)
			assertStatus(t, request(t, s, "GET", "/raw?root=prompts&path=Global/CLAUDE.md", "", ""), http.StatusOK)
			writeFile(t, s.promptDev, "notes/CLAUDE.md", "private")
			writeFile(t, s.promptDev, "tools/nested/repo/secret.md", "private")
			writeFile(t, s.promptDev, "tools/nested/repo/node_modules/CLAUDE.md", "private")
			w := request(t, s, "GET", "/raw?root=prompts&path="+url.QueryEscape(path), "", "")
			assertStatus(t, w, http.StatusBadRequest)
		})
	}
}

func TestPromptsSaveUpdatesSymlinkSource(t *testing.T) {
	s := promptServer(t)
	source := filepath.Join(filepath.Dir(s.promptGlobal), "instructions.txt")
	writeFile(t, filepath.Dir(source), filepath.Base(source), "source")
	link := filepath.Join(s.promptDev, "tools/nested/repo/src/AGENTS.md")
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	target := "/raw?root=prompts&path=dev/tools/nested/repo/src/AGENTS.md"
	loaded := request(t, s, "GET", target, "", "")
	assertStatus(t, loaded, http.StatusOK)
	assertStatus(t, request(t, s, "HEAD", target, "", ""), http.StatusOK)
	body := saveBody(t, "saved source", loaded.Header().Get("X-Mod-Time"))
	assertStatus(t, request(t, s, "PUT", target, "", body), http.StatusForbidden)
	assertStatus(t, request(t, s, "PUT", target, "http://localhost:7645", body), http.StatusOK)
	assertFile(t, source, "saved source")
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("instruction symlink replaced: %v, %v", info, err)
	}
	assertStatus(t, request(t, s, "PUT", target, "http://localhost:7645", saveBody(t, "stale", "old")), http.StatusConflict)
	assertStatus(t, request(t, s, "DELETE", target, "http://localhost:7645", ""), http.StatusForbidden)
	assertFile(t, source, "saved source")
}
