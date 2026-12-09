package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type sessionResult struct {
	ID        string `json:"id"`
	CWD       string `json:"cwd"`
	Timestamp string `json:"timestamp"`
	Snippet   string `json:"snippet"`
	Command   string `json:"command"`
}

type sessionSearchResults struct {
	Sessions  []sessionResult `json:"sessions"`
	Truncated bool            `json:"truncated"`
}

// handleSessionSearch searches the local Claude logs without exposing a file path parameter.
func (s *server) handleSessionSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, sessionSearchResults{Sessions: []sessionResult{}})
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	results, err := searchSessions(r.Context(), filepath.Join(home, ".claude", "projects"), q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, results)
}

// searchSessions streams rg matches so large transcripts do not need to fit in memory.
func searchSessions(parent context.Context, projects, q string) (sessionSearchResults, error) {
	results := sessionSearchResults{Sessions: []sessionResult{}}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	args := []string{"--no-config", "--json", "--fixed-strings", "--ignore-case", "--hidden", "--no-ignore", "--glob", "*.jsonl", "-e", q}
	var encodedQuery bytes.Buffer
	encoder := json.NewEncoder(&encodedQuery)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(q); err != nil {
		return results, err
	}
	if encoded := string(encodedQuery.Bytes()[1 : encodedQuery.Len()-2]); encoded != q {
		args = append(args, "-e", encoded)
	}
	args = append(args, "--", projects)
	cmd := exec.CommandContext(ctx, "rg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return results, err
	}
	defer stdout.Close()
	if err := cmd.Start(); err != nil {
		return results, fmt.Errorf("could not start rg: %w", err)
	}
	var event struct {
		Type string `json:"type"`
		Data struct {
			Path  struct{ Text string } `json:"path"`
			Lines struct{ Text string } `json:"lines"`
		} `json:"data"`
	}
	sessions := make(map[string]sessionResult)
	decoder := json.NewDecoder(stdout)
	decodeErr := decoder.Decode(&event)
	for decodeErr == nil && !results.Truncated {
		if event.Type == "match" {
			if match, ok := parseSessionMatch(event.Data.Path.Text, event.Data.Lines.Text, q); ok {
				previous, exists := sessions[match.ID]
				if !exists && len(sessions) == maxResults {
					results.Truncated = true
					cancel()
				} else if !exists || match.Timestamp < previous.Timestamp {
					sessions[match.ID] = match
				}
			}
		}
		if !results.Truncated {
			decodeErr = decoder.Decode(&event)
		}
	}
	if decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
		cancel()
	}
	waitErr := cmd.Wait()
	if !results.Truncated {
		var exitErr *exec.ExitError
		if waitErr != nil && !(errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1) {
			return results, fmt.Errorf("rg search failed: %v %s", waitErr, strings.TrimSpace(stderr.String()))
		}
		if decodeErr != nil && !errors.Is(decodeErr, io.EOF) {
			return results, fmt.Errorf("could not read rg results: %w", decodeErr)
		}
	}
	for _, session := range sessions {
		results.Sessions = append(results.Sessions, session)
	}
	sort.Slice(results.Sessions, func(i, j int) bool {
		if results.Sessions[i].Timestamp == results.Sessions[j].Timestamp {
			return results.Sessions[i].ID < results.Sessions[j].ID
		}
		return results.Sessions[i].Timestamp > results.Sessions[j].Timestamp
	})
	return results, nil
}

// parseSessionMatch keeps conversation text and maps subagent files to their parent session.
func parseSessionMatch(path, line, q string) (sessionResult, bool) {
	var record struct {
		Type      string `json:"type"`
		SessionID string `json:"sessionId"`
		CWD       string `json:"cwd"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &record) != nil || (record.Type != "user" && record.Type != "assistant") {
		return sessionResult{}, false
	}
	for _, text := range sessionTexts(record.Message.Content) {
		if snippet, ok := sessionSnippet(text, q); ok {
			id := record.SessionID
			if filepath.Base(filepath.Dir(path)) == "subagents" {
				id = filepath.Base(filepath.Dir(filepath.Dir(path)))
			}
			if id == "" {
				id = strings.TrimSuffix(filepath.Base(path), ".jsonl")
			}
			command := "claude --resume " + shellQuote(id)
			if record.CWD != "" {
				command = "cd " + shellQuote(record.CWD) + " && " + command
			}
			return sessionResult{id, record.CWD, record.Timestamp, snippet, command}, true
		}
	}
	return sessionResult{}, false
}

// sessionTexts reads strings and text blocks, including nested tool results.
func sessionTexts(content json.RawMessage) []string {
	var texts []string
	pending := []json.RawMessage{content}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		var text string
		if json.Unmarshal(current, &text) == nil {
			texts = append(texts, text)
		} else {
			var blocks []struct {
				Type    string          `json:"type"`
				Text    string          `json:"text"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(current, &blocks) == nil {
				for _, block := range blocks {
					switch block.Type {
					case "text":
						texts = append(texts, block.Text)
					case "tool_result":
						pending = append(pending, block.Content)
					}
				}
			}
		}
	}
	return texts
}

// sessionSnippet centers a short, readable excerpt on the matched text.
func sessionSnippet(text, q string) (string, bool) {
	lower := strings.ToLower(text)
	index := strings.Index(lower, strings.ToLower(q))
	if index < 0 {
		return "", false
	}
	runes := []rune(text)
	start := max(0, len([]rune(lower[:index]))-60)
	end := min(len(runes), start+220)
	snippet := strings.Join(strings.Fields(string(runes[start:end])), " ")
	if start > 0 {
		snippet = "..." + snippet
	}
	if end < len(runes) {
		snippet += "..."
	}
	return snippet, true
}

// shellQuote keeps shell metacharacters literal in copied resume commands.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
