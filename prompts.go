package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func skipPromptDirectory(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "-worktrees") {
		return true
	}
	switch name {
	case "node_modules", "vendor", "dist", "build", "coverage", "target", "out", "venv":
		return true
	}
	return false
}

// promptFiles maps visible instruction paths to their real source files.
func (s *server) promptFiles() map[string]string {
	files := make(map[string]string)
	add := func(path, source string) {
		real, err := filepath.EvalSymlinks(source)
		if err == nil {
			info, err := os.Stat(real)
			if err == nil && info.Mode().IsRegular() {
				files[path] = real
			}
		}
	}
	if s.promptGlobal != "" {
		add("Global/CLAUDE.md", s.promptGlobal)
	}
	if s.promptDev != "" {
		// Files under the -prompts folder show under that folder's own name.
		label := filepath.Base(s.promptDev)
		add(label+"/CLAUDE.md", filepath.Join(s.promptDev, "CLAUDE.md"))
		inRepo := make(map[string]bool)
		filepath.WalkDir(s.promptDev, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				if path != s.promptDev && skipPromptDirectory(entry.Name()) {
					return fs.SkipDir
				}
				git, gitErr := os.Stat(filepath.Join(path, ".git"))
				if gitErr == nil && !git.IsDir() {
					return fs.SkipDir
				}
				inRepo[path] = inRepo[filepath.Dir(path)] || gitErr == nil
			} else if inRepo[filepath.Dir(path)] && (entry.Name() == "CLAUDE.md" || entry.Name() == "AGENTS.md") {
				rel, err := filepath.Rel(s.promptDev, path)
				if err == nil {
					add(label+"/"+filepath.ToSlash(rel), path)
				}
			}
			return nil
		})
	}
	return files
}

func (s *server) promptTree() *node {
	root := &node{Name: "Prompts", Dir: true}
	nodes := map[string]*node{"": root}
	files := s.promptFiles()
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		parts := strings.Split(path, "/")
		for i, part := range parts {
			key := strings.Join(parts[:i+1], "/")
			if nodes[key] == nil {
				child := &node{Name: part, Path: key, Dir: i < len(parts)-1}
				nodes[key] = child
				parent := nodes[strings.Join(parts[:i], "/")]
				parent.Children = append(parent.Children, child)
			}
		}
	}
	return root
}

func (s *server) promptFile(path string) (string, string, error) {
	source, ok := s.promptFiles()[path]
	if !ok {
		return "", "", errors.New("unknown prompt path")
	}
	return filepath.Dir(source), filepath.Base(source), nil
}
