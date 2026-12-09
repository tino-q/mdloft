package main

import (
	"embed"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

//go:embed assets
var assetsFS embed.FS

func main() {
	if len(os.Args) > 1 && os.Args[1] == "draft" {
		if err := draftCommand(os.Args[2:], os.Stdout); err != nil {
			log.Fatalf("mdloft draft: %v", err)
		}
		return
	}
	addr := flag.String("addr", "127.0.0.1:7645", "listen address")
	cert := flag.String("cert", "", "TLS certificate file; with -key, serve HTTPS")
	key := flag.String("key", "", "TLS private key file")
	memory := flag.String("memory", "", "optional memory directory")
	skills := flag.String("skills", "", "optional Skills directory")
	prompts := flag.String("prompts", "", "optional directory to scan for CLAUDE.md and AGENTS.md files in git repos")
	drafting := flag.String("drafting", "", "optional private Drafting directory (created if missing)")
	canonical := flag.String("canonical-host", "", "optional host name; requests for other names (not localhost or IPs) redirect to it")
	backups := flag.String("backup-dir", "", "deleted-file backup directory (default: backups/deleted beside the executable)")
	flag.Parse()

	root := "."
	if flag.NArg() > 0 {
		root = flag.Arg(0)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		log.Fatalf("mdloft: %v", err)
	}
	fi, err := os.Stat(absRoot)
	if err != nil || !fi.IsDir() {
		log.Fatalf("mdloft: %s is not a directory", absRoot)
	}

	s := newServer(absRoot)
	s.canonicalHost = *canonical
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("mdloft: %v", err)
	}
	s.promptGlobal = filepath.Join(home, ".claude", "CLAUDE.md")
	if *prompts != "" {
		s.promptDev, err = configuredDirectory(*prompts)
		if err != nil {
			log.Fatalf("mdloft: %v", err)
		}
	}
	for name, path := range map[string]string{"memory": *memory, "skills": *skills} {
		if path != "" {
			dir, err := configuredDirectory(path)
			if err != nil {
				log.Fatalf("mdloft: %v", err)
			}
			s.roots[name] = dir
		}
	}
	if *drafting != "" {
		if err := os.MkdirAll(*drafting, 0o700); err != nil {
			log.Fatalf("mdloft: %v", err)
		}
		s.draftingDir, err = configuredDirectory(*drafting)
		if err != nil {
			log.Fatalf("mdloft: %v", err)
		}
		if err := os.Chmod(s.draftingDir, 0o700); err != nil {
			log.Fatalf("mdloft: %v", err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		log.Fatalf("mdloft: %v", err)
	}
	s.backupDir = filepath.Join(filepath.Dir(executable), "backups", "deleted")
	if *backups != "" {
		s.backupDir, err = filepath.Abs(*backups)
		if err != nil {
			log.Fatalf("mdloft: %v", err)
		}
	}
	go s.watchTree(time.Second)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		// requested port taken: fall back to a random free one, still loopback only
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Fatalf("mdloft: %v", err)
		}
	}
	if *cert != "" && *key != "" {
		go redirectToHTTPS()
		fmt.Printf("mdloft: serving %s at https://%s\n", absRoot, ln.Addr())
		log.Fatal(http.ServeTLS(ln, s.routes(), *cert, *key))
	}
	fmt.Printf("mdloft: serving %s at http://%s\n", absRoot, ln.Addr())
	log.Fatal(http.Serve(ln, s.routes()))
}

func configuredDirectory(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", path)
	}
	return real, nil
}

// redirectToHTTPS keeps plain http bookmarks working when TLS is on.
// Best effort: silently skips if port 80 is unavailable.
func redirectToHTTPS() {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hostOnly, _, err := net.SplitHostPort(host); err == nil {
			host = hostOnly
		}
		http.Redirect(w, r, "https://"+host+r.RequestURI, http.StatusMovedPermanently)
	})
	ln, err := net.Listen("tcp", ":80")
	if err != nil {
		return
	}
	http.Serve(ln, loopbackOnly(h))
}
