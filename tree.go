package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type node struct {
	Name     string  `json:"name"`
	Path     string  `json:"path"`
	Dir      bool    `json:"dir,omitempty"`
	Children []*node `json:"children,omitempty"`
	Blocked  bool    `json:"blocked,omitempty"`
}

func isMarkdown(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".md")
}

// buildTree lists directories and markdown files, skipping dotfiles and
// pruning directories with no markdown anywhere beneath them.
func buildTree(dir, rel string) *node {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.IsDir() != b.IsDir() {
			return a.IsDir()
		}
		return strings.ToLower(a.Name()) < strings.ToLower(b.Name())
	})
	n := &node{Name: filepath.Base(dir), Path: rel, Dir: true}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := name
		if rel != "" {
			childRel = rel + "/" + name
		}
		if e.IsDir() {
			child := buildTree(filepath.Join(dir, name), childRel)
			if child != nil && len(child.Children) > 0 {
				n.Children = append(n.Children, child)
			}
		} else if isMarkdown(name) {
			n.Children = append(n.Children, &node{Name: name, Path: childRel})
		}
	}
	return n
}

func treeSnapshot(root string) string {
	b, _ := json.Marshal(buildTree(root, ""))
	var snapshot strings.Builder
	snapshot.Write(b)
	filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".") && entry.IsDir() {
			return fs.SkipDir
		}
		if !entry.IsDir() && isMarkdown(entry.Name()) && !strings.HasPrefix(entry.Name(), ".") {
			if info, err := entry.Info(); err == nil {
				fmt.Fprintf(&snapshot, "\n%s:%d:%d", path, info.ModTime().UnixNano(), info.Size())
			}
		}
		return nil
	})
	return snapshot.String()
}
