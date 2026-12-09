package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

func localDraftClient(rawURL string) (*http.Client, *url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, err
	}
	// Reserved local names (.test, .localhost) are allowed; the dialer still refuses any non-loopback address.
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	local := host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".test") || (ip != nil && ip.IsLoopback())
	if !local || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, nil, errors.New("URL must be a local http(s) origin: localhost, a .test or .localhost name, or a loopback IP")
	}
	u.Path = ""
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, address := range addresses {
			if !address.IP.IsLoopback() {
				return nil, errors.New("refusing non-loopback draft server address")
			}
		}
		var dialErr error
		for _, address := range addresses {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
			if err == nil {
				return conn, nil
			}
			dialErr = err
		}
		return nil, fmt.Errorf("local draft server unavailable: %v", dialErr)
	}
	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			return errors.New("draft API redirects are not allowed")
		},
	}, u, nil
}

type draftBaseline struct {
	Hash     string `json:"hash"`
	FileHash string `json:"file_hash"`
}

type draftChange struct {
	draftReceipt
	Changed bool   `json:"changed"`
	Diff    string `json:"diff"`
}

func draftFileHash(message string) string {
	hash := sha256.Sum256([]byte(message))
	return hex.EncodeToString(hash[:])
}

func readDraftBaseline(file string) (draftBaseline, error) {
	var baseline draftBaseline
	data, err := os.ReadFile(file + ".hash")
	if err != nil {
		return baseline, err
	}
	if json.Unmarshal(data, &baseline) != nil || !validHash(baseline.Hash) || !validHash(baseline.FileHash) {
		return baseline, errors.New("invalid draft baseline in " + file + ".hash")
	}
	baseline.Hash = strings.ToLower(baseline.Hash)
	baseline.FileHash = strings.ToLower(baseline.FileHash)
	return baseline, nil
}

func readDraftMessage(file string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", errors.New("message file must contain valid UTF-8")
	}
	return string(data), nil
}

func acceptDraftFile(file, message, hash string) error {
	files, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer files.Close()
	message = normalizeDraftMessage(message)
	current, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err != nil || string(current) != message {
		if err := atomicWrite(files, filepath.Base(file), []byte(message), 0o600); err != nil {
			return err
		}
	}
	data, err := json.Marshal(draftBaseline{Hash: hash, FileHash: draftFileHash(message)})
	if err != nil {
		return err
	}
	return atomicWrite(files, filepath.Base(file)+".hash", data, 0o600)
}

func draftMessageDiff(before, after string) (string, error) {
	before, after = normalizeDraftMessage(before), normalizeDraftMessage(after)
	if before == after {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "mdloft-diff-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	oldFile, newFile := filepath.Join(dir, "before"), filepath.Join(dir, "after")
	if before != "" {
		before += "\n"
	}
	if after != "" {
		after += "\n"
	}
	if err := os.WriteFile(oldFile, []byte(before), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(newFile, []byte(after), 0o600); err != nil {
		return "", err
	}
	data, err := exec.Command("/usr/bin/diff", "-u", "--label", "saved", "--label", "accepted", oldFile, newFile).Output()
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		return "", fmt.Errorf("draft diff failed: %w", err)
	}
	return string(data), nil
}

func draftAPIRequest(client *http.Client, origin *url.URL, method, path string, input any, expected, ifChanged string, result any) (bool, error) {
	var payload []byte
	var err error
	if input != nil {
		payload, err = json.Marshal(input)
		if err != nil {
			return false, err
		}
	}
	r, err := http.NewRequest(method, origin.String()+path, bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	r.Header.Set("Origin", origin.String())
	if input != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if expected != "" {
		r.Header.Set("If-Match", `"`+strings.ToLower(expected)+`"`)
	}
	if ifChanged != "" {
		r.Header.Set("If-None-Match", `"`+strings.ToLower(ifChanged)+`"`)
	}
	response, err := client.Do(r)
	if err != nil {
		return false, fmt.Errorf("local draft API request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		return true, nil
	}
	if response.StatusCode >= 400 {
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("API %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	return false, json.NewDecoder(response.Body).Decode(result)
}

func draftCommand(args []string, output io.Writer) error {
	if len(args) == 0 {
		return errors.New("use create|list|read|update|sync|post; use draft --help for syntax")
	}
	if args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprintln(output, "Usage: mdloft draft create|list|read|update|sync|post [flags]\nUse mdloft draft <command> --help for command syntax.")
		return err
	}
	op, args := args[0], args[1:]
	if op == "post" {
		return postDraft(args, output)
	}
	switch op {
	case "create", "list", "read", "update", "sync":
	default:
		return fmt.Errorf("unknown draft command %q", op)
	}
	flags := flag.NewFlagSet("draft "+op, flag.ContinueOnError)
	flags.SetOutput(output)
	base := flags.String("url", "http://127.0.0.1:7645", "local service origin")
	var title, destination, file, ifChanged, expected string
	switch op {
	case "create", "update":
		titleHelp := "new draft title (optional)"
		if op == "create" {
			titleHelp = "draft title (required)"
		}
		flags.StringVar(&title, "title", "", titleHelp)
		flags.StringVar(&destination, "destination", "", "destination label, not a send target")
		flags.StringVar(&file, "file", "", "UTF-8 message file (required); baseline stored in F.hash")
		if op == "update" {
			flags.StringVar(&expected, "expected-hash", "", "expected revision; defaults to F.hash")
		}
	case "read":
		flags.StringVar(&ifChanged, "if-changed", "", "last known SHA-256 revision")
	case "sync":
		flags.StringVar(&file, "file", "", "UTF-8 message file (required); preserves unsent local edits")
	}
	flags.Usage = func() {
		syntax := map[string]string{"create": "--title TITLE --file F", "list": "", "read": "<id> [--if-changed HASH]", "update": "<id> --file F [--expected-hash HASH]", "sync": "<id> --file F"}
		fmt.Fprintf(output, "Usage: mdloft draft %s %s [flags]\n", op, syntax[op])
		flags.PrintDefaults()
	}
	id := ""
	if op == "read" || op == "update" || op == "sync" {
		if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
			flags.Usage()
			return nil
		}
		if len(args) == 0 || !validDraftID(args[0]) || strings.HasPrefix(args[0], "-") {
			return fmt.Errorf("%s requires a valid draft ID before flags", op)
		}
		id, args = args[0], args[1:]
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments; put flags after the command and ID")
	}
	if ifChanged != "" && !validHash(ifChanged) {
		return errors.New("--if-changed must be a SHA-256 hash")
	}
	if op == "create" && strings.TrimSpace(title) == "" {
		return errors.New("create requires --title and --file")
	}
	if (op == "create" || op == "update" || op == "sync") && file == "" {
		return fmt.Errorf("%s requires --file", op)
	}
	if op == "update" && expected == "" {
		baseline, err := readDraftBaseline(file)
		if err != nil {
			return fmt.Errorf("update requires --expected-hash or a valid F.hash baseline: %w", err)
		}
		expected = baseline.Hash
	}
	if op == "update" && !validHash(expected) {
		return errors.New("update requires a SHA-256 --expected-hash")
	}
	client, origin, err := localDraftClient(*base)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	encode := func(result any) error {
		encoder := json.NewEncoder(output)
		encoder.SetEscapeHTML(false)
		return encoder.Encode(result)
	}
	path := "/drafts/" + id
	switch op {
	case "list":
		var result any
		if _, err := draftAPIRequest(client, origin, http.MethodGet, "/drafts", nil, "", "", &result); err != nil {
			return err
		}
		return encode(result)
	case "read":
		var result draftRead
		unchanged, err := draftAPIRequest(client, origin, http.MethodGet, path, nil, "", ifChanged, &result)
		if err != nil {
			return err
		}
		if unchanged {
			return encode(map[string]any{"id": id, "hash": strings.ToLower(ifChanged), "unchanged": true})
		}
		result.Link = origin.String() + result.Link
		return encode(result)
	case "sync":
		result, err := syncDraftFile(client, origin, id, file)
		if err != nil {
			return err
		}
		return encode(result)
	}
	message, err := readDraftMessage(file)
	if err != nil {
		return err
	}
	input := draftInput{Message: &message}
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "title":
			input.Title = &title
		case "destination":
			input.Destination = &destination
		}
	})
	var previous draftRead
	diff := ""
	if op == "update" {
		if _, err := draftAPIRequest(client, origin, http.MethodGet, path, nil, "", "", &previous); err != nil {
			return err
		}
		if previous.Hash != strings.ToLower(expected) {
			return errors.New("API 409: Draft changed. Sync the latest draft and revise again.")
		}
		diff, err = draftMessageDiff(previous.Message, message)
		if err != nil {
			return err
		}
	}
	method := http.MethodPost
	if op == "update" {
		method = http.MethodPut
	} else {
		path = "/drafts"
	}
	var result draftReceipt
	if _, err := draftAPIRequest(client, origin, method, path, input, expected, "", &result); err != nil {
		return err
	}
	if err := acceptDraftFile(file, message, result.Hash); err != nil {
		return err
	}
	result.Link = origin.String() + result.Link
	if op == "create" {
		return encode(result)
	}
	return encode(draftChange{draftReceipt: result, Changed: result.Hash != previous.Hash, Diff: diff})
}

func syncDraftFile(client *http.Client, origin *url.URL, id, file string) (draftChange, error) {
	local, err := readDraftMessage(file)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return draftChange{}, err
	}
	baseline, baselineErr := readDraftBaseline(file)
	conditional := ""
	if exists && baselineErr == nil {
		conditional = baseline.Hash
	}
	var remote draftRead
	unchanged, err := draftAPIRequest(client, origin, http.MethodGet, "/drafts/"+id, nil, "", conditional, &remote)
	if err != nil {
		return draftChange{}, err
	}
	if unchanged {
		return draftChange{draftReceipt: draftReceipt{ID: id, Hash: conditional, Link: origin.String() + "/#!drafting/" + id}}, nil
	}
	if exists && baselineErr == nil && draftFileHash(local) != baseline.FileHash && remote.Hash != baseline.Hash {
		return draftChange{}, errors.New("both local file and saved draft changed; preserve local edits and resolve before sync")
	}
	if exists && baselineErr != nil && normalizeDraftMessage(local) != normalizeDraftMessage(remote.Message) {
		return draftChange{}, errors.New("missing valid baseline in F.hash; existing file differs from the saved draft")
	}
	diff, err := draftMessageDiff(local, remote.Message)
	if err != nil {
		return draftChange{}, err
	}
	if err := acceptDraftFile(file, remote.Message, remote.Hash); err != nil {
		return draftChange{}, err
	}
	return draftChange{draftReceipt: draftReceipt{ID: id, Hash: remote.Hash, Link: origin.String() + remote.Link}, Changed: !exists || baselineErr == nil && baseline.Hash != remote.Hash || diff != "", Diff: diff}, nil
}

// postedPrefix marks a draft's destination once `draft post` has sent it.
const postedPrefix = "Posted: "

var mergeRequestURLPattern = regexp.MustCompile(`^https://gitlab\.com/(.+?)/-/merge_requests/(\d+)/?$`)

// postGitLabNote posts body as a general merge request note through glab and returns the note ID.
// Tests replace it so they never reach GitLab.
var postGitLabNote = func(project, iid, body string) (int64, error) {
	bodyFile, err := os.CreateTemp("", "mdloft-note-*.md")
	if err != nil {
		return 0, err
	}
	defer os.Remove(bodyFile.Name())
	if _, err := bodyFile.WriteString(body); err != nil {
		bodyFile.Close()
		return 0, err
	}
	if err := bodyFile.Close(); err != nil {
		return 0, err
	}
	endpoint := "projects/" + url.PathEscape(project) + "/merge_requests/" + iid + "/notes"
	data, err := exec.Command("glab", "api", "-X", "POST", endpoint, "-F", "body=@"+bodyFile.Name()).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return 0, fmt.Errorf("glab: %v: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return 0, err
	}
	var note struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(data, &note); err != nil || note.ID == 0 {
		return 0, fmt.Errorf("unexpected glab response: %s", strings.TrimSpace(string(data)))
	}
	return note.ID, nil
}

// postDraft posts the latest saved draft text as a GitLab MR note and records the note URL as the draft destination.
func postDraft(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("draft post", flag.ContinueOnError)
	flags.SetOutput(output)
	base := flags.String("url", "http://127.0.0.1:7645", "local service origin")
	mergeRequest := flags.String("gitlab", "", "GitLab MR URL to post a general note on (required)")
	force := flags.Bool("force", false, "post even if the draft was already posted")
	flags.Usage = func() {
		fmt.Fprintln(output, "Usage: mdloft draft post <id> --gitlab MR_URL [--force] [flags]")
		flags.PrintDefaults()
	}
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		flags.Usage()
		return nil
	}
	if len(args) == 0 || !validDraftID(args[0]) || strings.HasPrefix(args[0], "-") {
		return errors.New("post requires a valid draft ID before flags")
	}
	id := args[0]
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments; put flags after the command and ID")
	}
	match := mergeRequestURLPattern.FindStringSubmatch(*mergeRequest)
	if match == nil {
		return errors.New("--gitlab must be https://gitlab.com/<project>/-/merge_requests/<iid>")
	}
	client, origin, err := localDraftClient(*base)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	var saved draftRead
	if _, err := draftAPIRequest(client, origin, http.MethodGet, "/drafts/"+id, nil, "", "", &saved); err != nil {
		return err
	}
	if strings.HasPrefix(saved.Destination, postedPrefix) && !*force {
		return fmt.Errorf("draft already posted (%s); use --force to post again", strings.TrimPrefix(saved.Destination, postedPrefix))
	}
	noteID, err := postGitLabNote(match[1], match[2], saved.Message)
	if err != nil {
		return err
	}
	noteURL := fmt.Sprintf("%s#note_%d", strings.TrimSuffix(*mergeRequest, "/"), noteID)
	destination := postedPrefix + noteURL
	input := draftInput{Message: &saved.Message, Destination: &destination}
	var receipt draftReceipt
	if _, err := draftAPIRequest(client, origin, http.MethodPut, "/drafts/"+id, input, saved.Hash, "", &receipt); err != nil {
		return fmt.Errorf("posted %s but could not record it on the draft: %w", noteURL, err)
	}
	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(map[string]any{"id": id, "note_url": noteURL})
}
