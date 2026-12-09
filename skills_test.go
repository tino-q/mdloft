package main

import (
	"archive/tar"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func skillsServer(t *testing.T) (*server, string) {
	t.Helper()
	s := newServer(t.TempDir())
	root := t.TempDir()
	s.roots["skills"] = root
	s.backupDir = t.TempDir()
	return s, root
}

func TestSkillsTreeLoadsOnlyImmediateChildrenWithoutExtensionFilters(t *testing.T) {
	s, root := skillsServer(t)
	writeFile(t, root, "sample/SKILL.md", "# Skill")
	writeFile(t, root, "sample/.config", "hidden text")
	writeFile(t, root, "sample/config.json", "{}")
	writeFile(t, root, "sample/node_modules/package/deep.js", "source")
	outside := t.TempDir()
	writeFile(t, outside, "private", "private")
	if err := os.Symlink(outside, filepath.Join(root, "sample", "outside")); err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "GET", "/tree?root=skills", "", "")
	assertStatus(t, w, http.StatusOK)
	var top node
	if err := json.Unmarshal(w.Body.Bytes(), &top); err != nil {
		t.Fatal(err)
	}
	if len(top.Children) != 1 || top.Children[0].Name != "sample" || !top.Children[0].Dir || len(top.Children[0].Children) != 0 {
		t.Fatalf("not a lazy top-level listing: %s", w.Body.String())
	}
	w = request(t, s, "GET", "/tree?root=skills&path=sample", "", "")
	assertStatus(t, w, http.StatusOK)
	var folder node
	if err := json.Unmarshal(w.Body.Bytes(), &folder); err != nil {
		t.Fatal(err)
	}
	if len(folder.Children) != 5 || folder.Children[0].Name != "node_modules" || len(folder.Children[0].Children) != 0 || !folder.Children[4].Blocked {
		t.Fatalf("wrong immediate children: %s", w.Body.String())
	}
	blocked := request(t, s, "GET", "/tree?root=skills&path=sample/outside", "", "")
	assertStatus(t, blocked, http.StatusBadRequest)
	search := request(t, s, "GET", "/search?root=skills&q=deep", "", "")
	assertStatus(t, search, http.StatusBadRequest)
}

func TestSkillsTextSavesPreserveModeAndRejectStaleWrites(t *testing.T) {
	for _, name := range []string{"SKILL.md", "config.json", "script.js", "script.py", "script.sh", "Dockerfile", "page.html"} {
		t.Run(name, func(t *testing.T) {
			s, root := skillsServer(t)
			writeFile(t, root, "sample/"+name, "original")
			path := filepath.Join(root, "sample", name)
			if err := os.Chmod(path, 0o751); err != nil {
				t.Fatal(err)
			}
			target := "/raw?root=skills&path=" + url.QueryEscape("sample/"+name)
			loaded := request(t, s, "GET", target, "", "")
			assertStatus(t, loaded, http.StatusOK)
			if loaded.Header().Get("Content-Type") != "text/plain; charset=utf-8" || loaded.Header().Get("X-Text-File") != "true" || loaded.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("unsafe source response: %v", loaded.Header())
			}
			content := "<script>window.sourceExecuted = true</script>\n"
			saved := request(t, s, "PUT", target, "http://localhost:7645", saveBody(t, content, loaded.Header().Get("X-Mod-Time")))
			assertStatus(t, saved, http.StatusOK)
			assertFile(t, path, content)
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o751 {
				t.Fatalf("script mode changed: %v, %v", info, err)
			}
			stale := request(t, s, "PUT", target, "http://localhost:7645", saveBody(t, "stale", loaded.Header().Get("X-Mod-Time")))
			assertStatus(t, stale, http.StatusConflict)
			assertFile(t, path, content)
			deleted := request(t, s, "DELETE", target, "http://localhost:7645", "")
			assertStatus(t, deleted, http.StatusForbidden)
		})
	}
}

func TestSkillsBinaryFilesAreDownloadOnly(t *testing.T) {
	s, root := skillsServer(t)
	writeFile(t, root, "sample/data.bin", "binary\x00data")
	target := "/raw?root=skills&path=sample/data.bin"
	loaded := request(t, s, "GET", target, "", "")
	assertStatus(t, loaded, http.StatusOK)
	if loaded.Body.String() != "binary\x00data" || loaded.Header().Get("X-Text-File") != "false" || !strings.HasPrefix(loaded.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("binary was not a download: %v %q", loaded.Header(), loaded.Body.String())
	}
	w := request(t, s, "PUT", target, "http://localhost:7645", saveBody(t, "overwrite", loaded.Header().Get("X-Mod-Time")))
	assertStatus(t, w, http.StatusForbidden)
	assertFile(t, filepath.Join(root, "sample/data.bin"), "binary\x00data")
}

func TestSkillsOutsideSymlinksCannotBeReadOrSaved(t *testing.T) {
	for _, method := range []string{"GET", "PUT"} {
		t.Run(method, func(t *testing.T) {
			s, root := skillsServer(t)
			outside := t.TempDir()
			writeFile(t, outside, "private", "private")
			if err := os.Symlink(filepath.Join(outside, "private"), filepath.Join(root, "outside")); err != nil {
				t.Fatal(err)
			}
			w := request(t, s, method, "/raw?root=skills&path=outside", "http://localhost:7645", "{}")
			assertStatus(t, w, http.StatusNotFound)
			assertFile(t, filepath.Join(outside, "private"), "private")
		})
	}
}

func TestSkillsDeleteBacksUpCompleteFolderAndSymlinkEntries(t *testing.T) {
	s, root := skillsServer(t)
	writeFile(t, root, "sample/SKILL.md", "# skill")
	writeFile(t, root, "sample/.hidden", "hidden")
	writeFile(t, root, "sample/nested/tool", "binary\x00data")
	if err := os.Chmod(filepath.Join(root, "sample/nested/tool"), 0o751); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	writeFile(t, outside, "private", "do not copy or delete")
	if err := os.Symlink(outside, filepath.Join(root, "sample", "outside")); err != nil {
		t.Fatal(err)
	}
	w := request(t, s, "DELETE", "/skills?name=sample", "http://localhost:7645", `{"confirm":"sample"}`)
	assertStatus(t, w, http.StatusOK)
	var response struct{ Backup string }
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(response.Backup)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	archive := tar.NewReader(f)
	entries := map[string]string{}
	for header, err := archive.Next(); err != io.EOF; header, err = archive.Next() {
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		entries[header.Name] = string(data)
		if header.Name == "sample/outside" && (header.Typeflag != tar.TypeSymlink || header.Linkname != outside) {
			t.Fatalf("outside symlink not preserved: %+v", header)
		}
		if header.Name == "sample/nested/tool" && header.Mode != 0o751 {
			t.Fatalf("backup lost script permissions: %o", header.Mode)
		}
	}
	want := map[string]string{"sample": "", "sample/SKILL.md": "# skill", "sample/.hidden": "hidden", "sample/nested": "", "sample/nested/tool": "binary\x00data", "sample/outside": ""}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("incomplete or expanded backup: %+v", entries)
	}
	if _, err := os.Stat(filepath.Join(root, "sample")); !os.IsNotExist(err) {
		t.Fatalf("skill not deleted: %v", err)
	}
	assertFile(t, filepath.Join(outside, "private"), "do not copy or delete")
}

func TestSkillsDeleteRejectsWrongTargetsAndMissingConfirmation(t *testing.T) {
	for _, target := range []struct{ name, confirm string }{{".", "."}, {"sample/nested", "sample/nested"}, {"../sample", "../sample"}, {"sample", "other"}, {"alias", "alias"}, {"file", "file"}} {
		t.Run(target.name+target.confirm, func(t *testing.T) {
			s, root := skillsServer(t)
			writeFile(t, root, "sample/nested/keep", "keep")
			writeFile(t, root, "file", "keep file")
			if err := os.Symlink("sample", filepath.Join(root, "alias")); err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(map[string]string{"confirm": target.confirm})
			w := request(t, s, "DELETE", "/skills?name="+url.QueryEscape(target.name), "http://localhost:7645", string(body))
			assertStatus(t, w, http.StatusBadRequest)
			assertFile(t, filepath.Join(root, "sample/nested/keep"), "keep")
		})
	}
}

func TestSkillsDeleteKeepsFolderWhenBackupFails(t *testing.T) {
	s, root := skillsServer(t)
	writeFile(t, root, "sample/keep", "keep")
	writeFile(t, s.backupDir, "blocked", "not a directory")
	s.backupDir = filepath.Join(s.backupDir, "blocked")
	w := request(t, s, "DELETE", "/skills?name=sample", "http://localhost:7645", `{"confirm":"sample"}`)
	assertStatus(t, w, http.StatusInternalServerError)
	assertFile(t, filepath.Join(root, "sample/keep"), "keep")
}

func TestSkillsDeleteRejectsBackupInsideSkills(t *testing.T) {
	s, root := skillsServer(t)
	writeFile(t, root, "sample/keep", "keep")
	s.backupDir = filepath.Join(root, "backups")
	w := request(t, s, "DELETE", "/skills?name=sample", "http://localhost:7645", `{"confirm":"sample"}`)
	assertStatus(t, w, http.StatusInternalServerError)
	assertFile(t, filepath.Join(root, "sample/keep"), "keep")
}
