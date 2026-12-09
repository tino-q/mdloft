package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// sessionSearchServer keeps every search inside temporary Claude logs.
func sessionSearchServer(t *testing.T) (*server, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	projects := filepath.Join(home, ".claude", "projects")
	writeFile(t, projects, "project/empty.jsonl", "{}\n")
	return newServer(t.TempDir()), projects
}

func TestSessionSearchFindsLiteralTextAndQuotesResumeCommand(t *testing.T) {
	s, projects := sessionSearchServer(t)
	writeFile(t, projects, "project/session-a.jsonl", `{"type":"user","sessionId":"session-a","cwd":"/tmp/claude work/it's $(echo nope)","timestamp":"2026-11-10T09:41:43.703Z","message":{"content":"https://example.slack.com/archives/C0123456789/p1700000000000000"}}`+"\n")
	writeFile(t, projects, "project/session-b.jsonl", `{"type":"user","sessionId":"session-b","cwd":"/tmp/work","timestamp":"2026-11-11T09:00:00Z","message":{"content":"https://exampleXslack.com/archives/C0123456789/p1700000000000000"}}`+"\n")
	query := "HTTPS://EXAMPLE.SLACK.COM/archives/C0123456789/p1700000000000000"
	w := request(t, s, "GET", "/sessions/search?q="+url.QueryEscape(query), "", "")
	assertStatus(t, w, http.StatusOK)
	var response struct {
		Sessions []struct {
			ID        string `json:"id"`
			CWD       string `json:"cwd"`
			Timestamp string `json:"timestamp"`
			Snippet   string `json:"snippet"`
			Command   string `json:"command"`
		} `json:"sessions"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 {
		t.Fatalf("want one literal match, got %s", w.Body.String())
	}
	got := response.Sessions[0]
	if got.ID != "session-a" || got.CWD != "/tmp/claude work/it's $(echo nope)" || got.Timestamp != "2026-11-10T09:41:43.703Z" {
		t.Fatalf("wrong session metadata: %+v", got)
	}
	if !strings.Contains(got.Snippet, "1700000000000000") {
		t.Fatalf("missing matched text: %q", got.Snippet)
	}
	if got.Command != `cd '/tmp/claude work/it'\''s $(echo nope)' && claude --resume 'session-a'` {
		t.Fatalf("unsafe resume command: %q", got.Command)
	}
	if response.Truncated {
		t.Fatal("single match must not be truncated")
	}
}

func TestSessionSearchReadsLongBlocksAndGroupsSubagents(t *testing.T) {
	s, projects := sessionSearchServer(t)
	parent := `{"type":"assistant","sessionId":"parent-session","cwd":"/tmp/work","timestamp":"2026-11-10T09:00:00Z","message":{"content":[{"type":"text","text":"` + strings.Repeat("context ", 20000) + `numeric_id here"}]}}` + "\n"
	writeFile(t, projects, "project/parent-session.jsonl", parent)
	writeFile(t, projects, "project/parent-session/subagents/agent-one.jsonl", `{"type":"user","sessionId":"parent-session","cwd":"/tmp/work","timestamp":"2026-11-10T10:00:00Z","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"numeric_id in a tool result"}]}]}}`+"\n")
	writeFile(t, projects, "project/unrelated.jsonl", `{"type":"api-request-blob","sessionId":"unrelated","message":{"content":"numeric_id"}}`+"\n")
	writeFile(t, projects, "project/metadata-only.jsonl", `{"type":"assistant","sessionId":"metadata-only","cwd":"/tmp/numeric_id","message":{"content":[{"type":"thinking","thinking":"numeric_id"},{"type":"text","text":"No matching conversation text"}]}}`+"\n")
	w := request(t, s, "GET", "/sessions/search?q=numeric_id", "", "")
	assertStatus(t, w, http.StatusOK)
	var response struct {
		Sessions []struct {
			ID      string `json:"id"`
			Snippet string `json:"snippet"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 || response.Sessions[0].ID != "parent-session" {
		t.Fatalf("want one resumable parent session, got %s", w.Body.String())
	}
	if !strings.Contains(response.Sessions[0].Snippet, "numeric_id here") || len(response.Sessions[0].Snippet) > 300 {
		t.Fatalf("want a short snippet around the match, got %q", response.Sessions[0].Snippet)
	}
}

func TestSessionSearchFindsQuotedHTML(t *testing.T) {
	s, projects := sessionSearchServer(t)
	writeFile(t, projects, "project/html-session.jsonl", `{"type":"user","sessionId":"html-session","cwd":"/tmp/work","timestamp":"2026-11-10T09:00:00Z","message":{"content":"check \"<div data-a='a&b'>\" please"}}`+"\n")
	w := request(t, s, "GET", "/sessions/search?q="+url.QueryEscape(`"<div data-a='a&b'>"`), "", "")
	assertStatus(t, w, http.StatusOK)
	var response struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 || response.Sessions[0].ID != "html-session" {
		t.Fatalf("want the session containing the quoted HTML, got %s", w.Body.String())
	}
}

func TestSessionSearchFindsSubagentOnlyMatch(t *testing.T) {
	s, projects := sessionSearchServer(t)
	writeFile(t, projects, "project/parent-session/subagents/agent-one.jsonl", `{"type":"user","sessionId":"parent-session","cwd":"/tmp/work","timestamp":"2026-11-10T10:00:00Z","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"--glob in a tool result"}]}]}}`+"\n")
	w := request(t, s, "GET", "/sessions/search?q=--glob", "", "")
	assertStatus(t, w, http.StatusOK)
	var response struct {
		Sessions []struct {
			ID      string `json:"id"`
			Snippet string `json:"snippet"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Sessions) != 1 || response.Sessions[0].ID != "parent-session" || response.Sessions[0].Snippet != "--glob in a tool result" {
		t.Fatalf("want the parent session for the tool result, got %s", w.Body.String())
	}
}

func TestSessionSearchReturnsEmptyForNoMatches(t *testing.T) {
	s, _ := sessionSearchServer(t)
	w := request(t, s, "GET", "/sessions/search?q=missing", "", "")
	assertStatus(t, w, http.StatusOK)
	var response struct {
		Sessions  []json.RawMessage `json:"sessions"`
		Truncated bool              `json:"truncated"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Sessions == nil || len(response.Sessions) != 0 || response.Truncated {
		t.Fatalf("want an empty result list, got %s", w.Body.String())
	}
}

func TestSessionSearchReportsMissingRipgrep(t *testing.T) {
	s, _ := sessionSearchServer(t)
	t.Setenv("PATH", t.TempDir())
	w := request(t, s, "GET", "/sessions/search?q=missing", "", "")
	assertStatus(t, w, http.StatusInternalServerError)
	if !strings.Contains(w.Body.String(), "rg") {
		t.Fatalf("want a useful ripgrep error, got %s", w.Body.String())
	}
}
