package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runDraftCLI(t *testing.T, args ...string) map[string]any {
	t.Helper()
	var output bytes.Buffer
	if err := draftCommand(args, &output); err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatalf("invalid JSON %q: %v", output.String(), err)
	}
	return result
}

func cliDraftFixture(t *testing.T) (*server, string, string, map[string]any) {
	t.Helper()
	s := draftServer(t)
	api := httptest.NewServer(s.routes())
	t.Cleanup(api.Close)
	file := filepath.Join(t.TempDir(), "message.txt")
	writeFile(t, filepath.Dir(file), filepath.Base(file), "First line\nOld line\nLast line\n")
	created := runDraftCLI(t, "create", "--url", api.URL, "--title", "Sync test", "--file", file)
	return s, api.URL, file, created
}

func readSidecar(t *testing.T, file string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(file + ".hash")
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]string
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file + ".hash")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("sidecar is not private: %v %v", info, err)
	}
	return result
}

func TestDraftEquivalentLegacySavePreservesStoredRecord(t *testing.T) {
	s := draftServer(t)
	record := draft{ID: "legacy", Title: "Legacy", Message: "First  \r\nSecond\r\n\r\n", Updated: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	data, _ := json.MarshalIndent(record, "", "  ")
	path := filepath.Join(s.draftingDir, "legacy.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	saved := draftRequest(t, s, "PUT", "/drafts/legacy", draftHash(record), `{"message":"First  \nSecond\n"}`)
	assertStatus(t, saved, http.StatusOK)
	if decodeJSON[draftReceipt](t, saved).Hash != draftHash(record) {
		t.Fatal("equivalent save changed revision")
	}
	assertFile(t, path, string(data))
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(info.ModTime()) {
		t.Fatal("equivalent save changed file timestamp")
	}
	metadata := draftRequest(t, s, "PUT", "/drafts/legacy", draftHash(record), `{"message":"First  \nSecond\n","destination":"Review"}`)
	assertStatus(t, metadata, http.StatusOK)
	if decodeJSON[draftReceipt](t, metadata).Hash == draftHash(record) {
		t.Fatal("metadata edit did not change revision")
	}
	read := decodeJSON[draftRead](t, draftRequest(t, s, "GET", "/drafts/legacy", "", ""))
	if read.Message != "First  \nSecond" || read.Destination != "Review" {
		t.Fatalf("real write was not normalized: %+v", read)
	}
}

func TestDraftCLIUpdateUsesSidecarAndPrintsDiff(t *testing.T) {
	s, origin, file, created := cliDraftFixture(t)
	baseline := readSidecar(t, file)
	if baseline["hash"] != created["hash"] || !validHash(baseline["file_hash"]) {
		t.Fatalf("invalid sidecar: %v", baseline)
	}
	assertFile(t, file, "First line\nOld line\nLast line")
	writeFile(t, filepath.Dir(file), filepath.Base(file), "First line\r\nNew line\rLast line\n\n")
	result := runDraftCLI(t, "update", created["id"].(string), "--url", origin, "--file", file)
	if result["changed"] != true || result["hash"] == created["hash"] || result["message"] != nil {
		t.Fatalf("invalid result: %v", result)
	}
	diff, _ := result["diff"].(string)
	if !strings.Contains(diff, "-Old line") || !strings.Contains(diff, "+New line") || !strings.Contains(diff, "@@") {
		t.Fatalf("missing unified diff: %q", diff)
	}
	assertFile(t, file, "First line\nNew line\nLast line")
	if readSidecar(t, file)["hash"] != result["hash"] {
		t.Fatal("sidecar did not follow accepted revision")
	}
	read := draftRequest(t, s, "GET", "/drafts/"+created["id"].(string), "", "")
	var response map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response["unchanged"] != false {
		t.Fatalf("changed read lacks explicit false: %s", read.Body.String())
	}
}

func TestDraftCLISyncHumanEditAndUnchangedFile(t *testing.T) {
	s, origin, file, created := cliDraftFixture(t)
	id := created["id"].(string)
	updated := draftRequest(t, s, "PUT", "/drafts/"+id, created["hash"].(string), `{"message":"First line\nHuman edit\nLast line"}`)
	assertStatus(t, updated, http.StatusOK)
	result := runDraftCLI(t, "sync", id, "--url", origin, "--file", file)
	if result["changed"] != true || !strings.Contains(result["diff"].(string), "+Human edit") || result["message"] != nil {
		t.Fatalf("wrong sync result: %v", result)
	}
	assertFile(t, file, "First line\nHuman edit\nLast line")
	info, _ := os.Stat(file)
	unchanged := runDraftCLI(t, "sync", id, "--url", origin, "--file", file)
	after, _ := os.Stat(file)
	if unchanged["changed"] != false || unchanged["diff"] != "" || !after.ModTime().Equal(info.ModTime()) {
		t.Fatalf("unchanged sync touched file: %v", unchanged)
	}
}

func TestDraftCLISyncPreservesUnsentEditsOnRemoteChange(t *testing.T) {
	s, origin, file, created := cliDraftFixture(t)
	id := created["id"].(string)
	before, err := os.ReadFile(file + ".hash")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Dir(file), filepath.Base(file), "Unsent local edit\n")
	remote := draftRequest(t, s, "PUT", "/drafts/"+id, created["hash"].(string), `{"message":"Human edit"}`)
	assertStatus(t, remote, http.StatusOK)
	var output bytes.Buffer
	err = draftCommand([]string{"sync", id, "--url", origin, "--file", file}, &output)
	if err == nil || !strings.Contains(err.Error(), "local") {
		t.Fatalf("expected local-edit conflict: %v", err)
	}
	assertFile(t, file, "Unsent local edit\n")
	assertFile(t, file+".hash", string(before))
	if output.Len() != 0 {
		t.Fatalf("conflict leaked text: %s", output.String())
	}
}

func TestDraftCLIStaleUpdatePreservesCandidateAndSidecar(t *testing.T) {
	s, origin, file, created := cliDraftFixture(t)
	id := created["id"].(string)
	before, err := os.ReadFile(file + ".hash")
	if err != nil {
		t.Fatal(err)
	}
	remote := draftRequest(t, s, "PUT", "/drafts/"+id, created["hash"].(string), `{"message":"Human edit"}`)
	assertStatus(t, remote, http.StatusOK)
	writeFile(t, filepath.Dir(file), filepath.Base(file), "Rejected candidate\r\n")
	var output bytes.Buffer
	err = draftCommand([]string{"update", id, "--url", origin, "--file", file}, &output)
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("expected stale revision conflict: %v", err)
	}
	assertFile(t, file, "Rejected candidate\r\n")
	assertFile(t, file+".hash", string(before))
	if output.Len() != 0 || strings.Contains(err.Error(), "Rejected candidate") {
		t.Fatalf("conflict leaked candidate: %s %v", output.String(), err)
	}
}

func TestDraftCLISyncEstablishesBaseline(t *testing.T) {
	for _, tc := range []struct {
		name, content, wantDiff string
		exists, accepted        bool
	}{
		{name: "missing file", accepted: true, wantDiff: "--- saved\n+++ accepted\n@@ -0,0 +1,3 @@\n+First line\n+Old line\n+Last line\n"},
		{name: "equivalent existing file", content: "First line\r\nOld line\r\nLast line\n", exists: true, accepted: true},
		{name: "unknown local edits", content: "Unsent text\n", exists: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, origin, _, created := cliDraftFixture(t)
			file := filepath.Join(t.TempDir(), "new.txt")
			if tc.exists {
				writeFile(t, filepath.Dir(file), filepath.Base(file), tc.content)
			}
			var output bytes.Buffer
			err := draftCommand([]string{"sync", created["id"].(string), "--url", origin, "--file", file}, &output)
			checkBaselineResult(t, file, created["hash"].(string), tc.content, tc.wantDiff, output.Bytes(), tc.accepted, err)
		})
	}
}

func checkBaselineResult(t *testing.T, file, hash, original, wantDiff string, output []byte, accepted bool, err error) {
	t.Helper()
	if accepted {
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(output, &result); err != nil {
			t.Fatal(err)
		}
		if result["diff"] != wantDiff {
			t.Fatalf("wrong initial sync diff: %q", result["diff"])
		}
		assertFile(t, file, "First line\nOld line\nLast line")
		if readSidecar(t, file)["hash"] != hash {
			t.Fatal("missing baseline revision")
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("expected missing baseline error: %v", err)
	}
	assertFile(t, file, original)
	if _, err := os.Stat(file + ".hash"); !os.IsNotExist(err) {
		t.Fatalf("rejected baseline created sidecar: %v", err)
	}
}

func TestDraftCLISyncMetadataChangeHasEmptyDiff(t *testing.T) {
	s, origin, file, created := cliDraftFixture(t)
	id := created["id"].(string)
	saved := draftRequest(t, s, "PUT", "/drafts/"+id, created["hash"].(string), `{"message":"First line\nOld line\nLast line","title":"New title"}`)
	assertStatus(t, saved, http.StatusOK)
	info, _ := os.Stat(file)
	result := runDraftCLI(t, "sync", id, "--url", origin, "--file", file)
	after, _ := os.Stat(file)
	if result["changed"] != true || result["diff"] != "" || !after.ModTime().Equal(info.ModTime()) {
		t.Fatalf("metadata sync changed text: %v", result)
	}
	if readSidecar(t, file)["hash"] == created["hash"] {
		t.Fatal("metadata revision was not accepted")
	}
}

func TestDraftCLIHelpDoesNotUseServer(t *testing.T) {
	for _, op := range []string{"", "create", "list", "read", "update", "sync"} {
		for _, help := range []string{"--help", "-h"} {
			t.Run(op+help, func(t *testing.T) {
				args := []string{help}
				if op != "" {
					args = []string{op, help, "--url", "http://127.0.0.1:1"}
				}
				var output bytes.Buffer
				if err := draftCommand(args, &output); err != nil || output.Len() == 0 {
					t.Fatalf("help failed: %q %v", output.String(), err)
				}
			})
		}
	}
}

func TestDraftCLIRejectsUnknownFlagsAndCommands(t *testing.T) {
	for _, args := range [][]string{{"unknown"}, {"list", "--unknown"}, {"sync", "id", "--unknown"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			if err := draftCommand(args, io.Discard); err == nil {
				t.Fatal("unknown syntax was accepted")
			}
		})
	}
}

func TestDraftCLIConditionalWriteRejectsEditAfterPreflight(t *testing.T) {
	s := draftServer(t)
	created := createDraft(t, s)
	var human draftReceipt
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			saved := draftRequest(t, s, "PUT", "/drafts/"+created.ID, created.Hash, `{"message":"Human edit after preflight"}`)
			human = decodeJSON[draftReceipt](t, saved)
		}
		s.routes().ServeHTTP(w, r)
	}))
	defer api.Close()
	file := filepath.Join(t.TempDir(), "candidate.txt")
	writeFile(t, filepath.Dir(file), filepath.Base(file), "Candidate\r\n")
	var output bytes.Buffer
	err := draftCommand([]string{"update", created.ID, "--url", api.URL, "--file", file, "--expected-hash", created.Hash}, &output)
	if err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("conditional write missed concurrent edit: %v", err)
	}
	assertFile(t, file, "Candidate\r\n")
	if _, err := os.Stat(file + ".hash"); !os.IsNotExist(err) {
		t.Fatalf("rejected write created sidecar: %v", err)
	}
	latest := decodeJSON[draftRead](t, draftRequest(t, s, "GET", "/drafts/"+created.ID, "", ""))
	if latest.Hash != human.Hash || latest.Message != "Human edit after preflight" || output.Len() != 0 {
		t.Fatalf("concurrent edit was lost or leaked: %+v %s", latest, output.String())
	}
}

func TestDraftCLISyncUnchangedRemotePreservesLocalEdits(t *testing.T) {
	_, origin, file, created := cliDraftFixture(t)
	before, err := os.ReadFile(file + ".hash")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Dir(file), filepath.Base(file), "Unsent local text\r\n")
	result := runDraftCLI(t, "sync", created["id"].(string), "--url", origin, "--file", file)
	if result["changed"] != false || result["hash"] != created["hash"] || result["diff"] != "" {
		t.Fatalf("wrong unchanged result: %v", result)
	}
	assertFile(t, file, "Unsent local text\r\n")
	assertFile(t, file+".hash", string(before))
}

func TestDraftCLINormalizedNoOpUpdateKeepsRevision(t *testing.T) {
	_, origin, file, created := cliDraftFixture(t)
	writeFile(t, filepath.Dir(file), filepath.Base(file), "First line\rOld line\r\nLast line\r\n\r\n")
	result := runDraftCLI(t, "update", created["id"].(string), "--url", origin, "--file", file)
	if result["changed"] != false || result["hash"] != created["hash"] || result["diff"] != "" {
		t.Fatalf("equivalent update created revision or diff: %v", result)
	}
	assertFile(t, file, "First line\nOld line\nLast line")
	if readSidecar(t, file)["hash"] != created["hash"] {
		t.Fatal("no-op update changed baseline revision")
	}
}

func TestDraftCreatePreservesSpacesWhileNormalizingLineBreaks(t *testing.T) {
	s := draftServer(t)
	saved := draftRequest(t, s, "POST", "/drafts", "", `{"title":"Spaces","message":"  First  \r\nSecond \rTail \n \n\n"}`)
	assertStatus(t, saved, http.StatusCreated)
	created := decodeJSON[draftReceipt](t, saved)
	latest := decodeJSON[draftRead](t, draftRequest(t, s, "GET", "/drafts/"+created.ID, "", ""))
	if latest.Message != "  First  \nSecond \nTail \n " {
		t.Fatalf("spaces were changed: %q", latest.Message)
	}
}

func TestDraftCLIPostRecordsNoteAndBlocksRepeats(t *testing.T) {
	_, origin, _, created := cliDraftFixture(t)
	id := created["id"].(string)
	var posted []string
	original := postGitLabNote
	postGitLabNote = func(project, iid, body string) (int64, error) {
		posted = append(posted, project+"!"+iid+":"+body)
		return 42, nil
	}
	t.Cleanup(func() { postGitLabNote = original })
	mr := "https://gitlab.com/example-group/example-app/-/merge_requests/42"

	result := runDraftCLI(t, "post", id, "--url", origin, "--gitlab", mr)
	if result["note_url"] != mr+"#note_42" {
		t.Fatalf("invalid result: %v", result)
	}
	if len(posted) != 1 || posted[0] != "example-group/example-app!42:First line\nOld line\nLast line" {
		t.Fatalf("invalid post: %q", posted)
	}
	read := runDraftCLI(t, "read", id, "--url", origin)
	if read["destination"] != "Posted: "+mr+"#note_42" || read["message"] != "First line\nOld line\nLast line" {
		t.Fatalf("draft not recorded: %v", read)
	}
	if err := draftCommand([]string{"post", id, "--url", origin, "--gitlab", mr}, io.Discard); err == nil || !strings.Contains(err.Error(), "already posted") {
		t.Fatalf("repeat post not blocked: %v", err)
	}

	if len(posted) != 1 {
		t.Fatalf("rejected drafts reached GitLab: %q", posted)
	}
}
