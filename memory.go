package main

import (
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type memoryFile struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Modified    string `json:"modified"`
}

func (s *server) handleMemories(w http.ResponseWriter, r *http.Request) {
	root, ok := s.roots["memory"]
	if !ok {
		http.NotFound(w, r)
		return
	}
	files, err := os.OpenRoot(root)
	if err != nil {
		http.Error(w, "memory root unavailable", http.StatusInternalServerError)
		return
	}
	defer files.Close()
	index, err := files.ReadFile("MEMORY.md")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		http.Error(w, "could not read MEMORY.md", http.StatusInternalServerError)
		return
	}
	linked := map[string]bool{}
	for _, path := range indexLinks(string(index)) {
		linked[path] = true
	}
	rows := []memoryFile{}
	unlinked := []string{}
	err = fs.WalkDir(files.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "." {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !isMarkdown(path) || strings.EqualFold(path, "MEMORY.md") {
			return nil
		}
		info, err := files.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		data, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		row := memoryFile{Path: path, Name: entry.Name(), Modified: info.ModTime().Format(time.RFC3339Nano)}
		readFrontmatter(string(data), &row)
		rows = append(rows, row)
		if !linked[path] {
			unlinked = append(unlinked, path)
		}
		return nil
	})
	if err != nil {
		http.Error(w, "could not list memories", http.StatusInternalServerError)
		return
	}
	missing := []string{}
	for path := range linked {
		info, err := files.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			missing = append(missing, path)
		}
	}
	sort.Strings(missing)
	writeJSON(w, struct {
		Files    []memoryFile `json:"files"`
		Unlinked []string     `json:"unlinked"`
		Missing  []string     `json:"missing"`
	}{rows, unlinked, missing})
}

var markdownLink = regexp.MustCompile(`\]\(([^)]+)\)`)

func indexLinks(index string) []string {
	var paths []string
	for _, match := range markdownLink.FindAllStringSubmatch(index, -1) {
		u, err := url.Parse(match[1])
		if err == nil && u.Scheme == "" && u.Host == "" && filepath.IsLocal(u.Path) && isMarkdown(u.Path) {
			paths = append(paths, filepath.ToSlash(filepath.Clean(u.Path)))
		}
	}
	return paths
}

func removeIndexLinks(index, rel string) string {
	var kept strings.Builder
	for _, line := range strings.SplitAfter(index, "\n") {
		remove := false
		for _, path := range indexLinks(line) {
			remove = remove || path == rel
		}
		if !remove {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

func readFrontmatter(source string, row *memoryFile) {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	if !strings.HasPrefix(source, "---\n") {
		return
	}
	_, frontmatter, _ := strings.Cut(source, "---\n")
	frontmatter, _, closed := strings.Cut(frontmatter, "\n---")
	if !closed {
		return
	}
	metadata := false
	for _, line := range strings.Split(frontmatter, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok {
			nested := len(line) > len(strings.TrimLeft(line, " \t"))
			if !nested {
				metadata = key == "metadata"
			}
			value = yamlString(value)
			switch {
			case !nested && key == "name" && value != "":
				row.Name = value
			case !nested && key == "description":
				row.Description = value
			case nested && metadata && key == "type":
				row.Type = value
			}
		}
	}
}

func yamlString(value string) string {
	value = strings.TrimSpace(value)
	if unquoted, err := strconv.Unquote(value); err == nil {
		return unquoted
	}
	if len(value) >= 2 && strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'") {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	value, _, _ = strings.Cut(value, " #")
	return strings.TrimSpace(value)
}
