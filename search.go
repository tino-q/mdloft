package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxResults       = 60
	maxSearchedBytes = 1 << 20
)

type result struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Dir     bool   `json:"dir,omitempty"`
	Match   string `json:"match"`
	Line    int    `json:"line,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

// search returns name matches (files and folders) first, then content
// matches inside markdown files, capped at maxResults.
func search(root, q string) []result {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return nil
	}
	var names, contents []result
	files, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer files.Close()
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.Contains(strings.ToLower(name), q) {
				names = append(names, result{Path: rel, Name: name, Dir: true, Match: "name"})
			}
			return nil
		}
		if !isMarkdown(name) {
			return nil
		}
		if _, err := files.Stat(rel); err != nil {
			return nil
		}
		if strings.Contains(strings.ToLower(name), q) {
			names = append(names, result{Path: rel, Name: name, Match: "name"})
			return nil
		}
		if len(contents) >= maxResults {
			return nil
		}
		fi, infoErr := d.Info()
		if infoErr != nil || fi.Size() > maxSearchedBytes {
			return nil
		}
		data, readErr := files.ReadFile(rel)
		if readErr != nil {
			return nil
		}
		text := string(data)
		idx := strings.Index(strings.ToLower(text), q)
		if idx < 0 {
			return nil
		}
		line := 1 + strings.Count(text[:idx], "\n")
		contents = append(contents, result{
			Path:    rel,
			Name:    name,
			Match:   "content",
			Line:    line,
			Snippet: extractLine(text, idx),
		})
		return nil
	})
	out := append(names, contents...)
	if len(out) > maxResults {
		out = out[:maxResults]
	}
	return out
}

func extractLine(text string, idx int) string {
	start := strings.LastIndexByte(text[:idx], '\n') + 1
	end := strings.IndexByte(text[idx:], '\n')
	if end < 0 {
		end = len(text)
	} else {
		end += idx
	}
	line := strings.TrimSpace(text[start:end])
	if len(line) > 160 {
		line = line[:160] + "..."
	}
	return line
}
