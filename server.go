package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type server struct {
	promptGlobal string
	promptDev    string
	roots        map[string]string
	backupDir    string
	draftingDir  string
	writeMu      sync.Mutex

	mu       sync.Mutex
	clients  map[chan struct{}]struct{}
	lastTree string
	// canonicalHost, when set, is the host name other names redirect to.
	canonicalHost string
}

func newServer(root string) *server {
	return &server{roots: map[string]string{"work": root}, backupDir: "backups/deleted", clients: make(map[chan struct{}]struct{})}
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.Handle("/assets/", http.FileServerFS(assetsFS))
	mux.HandleFunc("/tree", s.handleTree)
	mux.HandleFunc("/raw", s.handleRaw)
	mux.HandleFunc("/search", s.handleSearch)
	mux.HandleFunc("GET /sessions/search", s.handleSessionSearch)
	mux.HandleFunc("/events", s.handleEvents)
	mux.HandleFunc("GET /roots", s.handleRoots)
	mux.HandleFunc("GET /memories", s.handleMemories)
	mux.HandleFunc("DELETE /skills", s.handleDeleteSkill)
	mux.HandleFunc("/drafts", s.handleDrafts)
	mux.HandleFunc("/drafts/", s.handleDraft)
	return loopbackOnly(s.canonicalRedirect(mux))
}

// canonicalRedirect sends page loads (GET / on another host name) to canonicalHost, keeping the port.
// The API and assets answer under every name, so scripts that still use an old name keep working.
// localhost and IP addresses are never redirected.
func (s *server) canonicalRedirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port := r.Host, ""
		if h, p, err := net.SplitHostPort(r.Host); err == nil {
			host, port = h, p
		}
		if s.canonicalHost == "" || r.URL.Path != "/" || (r.Method != http.MethodGet && r.Method != http.MethodHead) || strings.EqualFold(host, s.canonicalHost) || strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil {
			next.ServeHTTP(w, r)
			return
		}
		target := s.canonicalHost
		if port != "" {
			target = net.JoinHostPort(target, port)
		}
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		http.Redirect(w, r, scheme+"://"+target+r.URL.RequestURI(), http.StatusMovedPermanently)
	})
}

// loopbackOnly rejects non-local connections. Needed because macOS lets
// non-root bind privileged ports only on the wildcard interface, so a
// port 80 listener is wildcard and must be fenced back to localhost.
func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// resolve maps a slash-separated relative path to an absolute path,
// guaranteed to stay inside the served root.
func resolve(root, rel string) (string, error) {
	if !filepath.IsLocal(rel) {
		return "", errors.New("path outside root")
	}
	p := filepath.Join(root, filepath.FromSlash(rel))
	if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
		return "", errors.New("path outside root")
	}
	return p, nil
}

func (s *server) requestRoot(r *http.Request) (string, string, error) {
	name := r.URL.Query().Get("root")
	if name == "" {
		name = "work"
	}
	root, ok := s.roots[name]
	if !ok {
		return "", "", errors.New("unknown root")
	}
	return name, root, nil
}

func (s *server) handleRoots(w http.ResponseWriter, r *http.Request) {
	names := []string{"work"}
	for _, name := range []string{"memory", "skills"} {
		if _, ok := s.roots[name]; ok {
			names = append(names, name)
		}
	}
	if s.draftingDir != "" {
		names = append(names, "drafting")
	}
	if s.promptGlobal != "" || s.promptDev != "" {
		names = append(names, "prompts")
	}
	writeJSON(w, names)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(value)
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	b, err := assetsFS.ReadFile("assets/index.html")
	if err != nil {
		http.Error(w, "missing index", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b)
}

func (s *server) handleTree(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("root") == "prompts" {
		writeJSON(w, s.promptTree())
		return
	}
	name, root, err := s.requestRoot(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if name == "skills" {
		tree, err := skillChildren(root, r.URL.Query().Get("path"))
		if err != nil {
			http.Error(w, "directory unavailable", http.StatusBadRequest)
			return
		}
		writeJSON(w, tree)
		return
	}
	writeJSON(w, buildTree(root, ""))
}

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	name, root, err := s.requestRoot(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if name == "skills" {
		http.Error(w, "Skills uses on-demand folder browsing, not recursive search", http.StatusBadRequest)
		return
	}
	results := search(root, r.URL.Query().Get("q"))
	if results == nil {
		results = []result{}
	}
	writeJSON(w, results)
}

// handleEvents is an SSE stream. It carries two signals:
// tree changes (broadcast from watchTree) and changes to the one
// file this connection declared via ?path= (polled here, 500ms).
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	_, root, err := s.requestRoot(r)
	rel := r.URL.Query().Get("path")
	if r.URL.Query().Get("root") == "prompts" {
		root, rel, err = s.promptFile(rel)
	}
	if r.URL.Query().Get("root") == "drafting" && s.draftingDir != "" {
		root, err = s.draftingDir, nil
		if rel != "" {
			if !validDraftID(rel) {
				http.Error(w, "invalid draft ID", http.StatusBadRequest)
				return
			}
			rel += ".json"
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	files, err := os.OpenRoot(root)
	if err != nil {
		http.Error(w, "root unavailable", http.StatusInternalServerError)
		return
	}
	defer files.Close()
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")

	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.clients[ch] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.clients, ch)
		s.mu.Unlock()
	}()

	var watched string
	if rel != "" {
		if _, err := resolve(root, rel); err == nil {
			watched = rel
		}
	}
	var lastMod time.Time
	var lastSize int64
	missing := false
	if watched != "" {
		if fi, err := files.Stat(watched); err == nil {
			lastMod, lastSize = fi.ModTime(), fi.Size()
		} else {
			missing = true
		}
	}

	send := func(event string) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: 1\n\n", event); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	if !send("hello") {
		return
	}

	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if !send("tree") {
				return
			}
		case <-tick.C:
			if watched == "" {
				continue
			}
			fi, err := files.Stat(watched)
			if err != nil {
				if !missing {
					missing = true
					if !send("deleted") {
						return
					}
				}
				continue
			}
			if missing || !fi.ModTime().Equal(lastMod) || fi.Size() != lastSize {
				missing = false
				lastMod, lastSize = fi.ModTime(), fi.Size()
				if !send("changed") {
					return
				}
			}
		}
	}
}

// watchTree diffs a structural snapshot of the tree every interval and
// notifies all connected SSE clients when entries appear or disappear.
func (s *server) watchTree(interval time.Duration) {
	for {
		snap := treeSnapshot(s.roots["work"])
		if root, ok := s.roots["memory"]; ok {
			snap += treeSnapshot(root)
		}
		if root, ok := s.roots["skills"]; ok {
			snap += shallowSnapshot(root)
		}
		if s.draftingDir != "" {
			snap += shallowSnapshot(s.draftingDir)
		}
		s.mu.Lock()
		changed := s.lastTree != "" && snap != s.lastTree
		s.lastTree = snap
		var chans []chan struct{}
		if changed {
			for ch := range s.clients {
				chans = append(chans, ch)
			}
		}
		s.mu.Unlock()
		for _, ch := range chans {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		time.Sleep(interval)
	}
}
