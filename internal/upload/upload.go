// Package upload serves a task's drop page: files dropped into it are saved
// under the task's uploads directory and their paths typed into the agent pane.
package upload

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// maxRequestBytes caps one upload request's body, every file in it together.
	maxRequestBytes = 100 << 20

	// PingPath answers with the server's build id.
	PingPath = "/ping"

	// VersionHeader carries the server's build id on the ping.
	VersionHeader = "X-Bosun-Version"

	// forbiddenHostText answers a request addressed to a name the server does not serve.
	forbiddenHostText = "This upload server only answers on localhost or the host in upload_url_base."

	// notFoundText answers every unknown path alike, so it leaks nothing.
	notFoundText = "This upload link is not valid. Press the upload key (M-u by default) in the task for its current link."
)

// Task is what the handler needs about one task.
type Task struct {
	Slug      string // task slug
	Name      string // display name for the page
	Token     string // "" means no link
	Session   string // agent tmux session name
	UploadDir string // absolute uploads directory
}

// Tasks finds a task by slug. found is false when no such task exists.
type Tasks interface {
	Lookup(slug string) (t Task, found bool, err error)
}

// Typer types into a task's agent pane.
type Typer interface {
	// PasteText pastes text into session's agent pane as one paste, no Enter.
	// ok is false when the session does not exist.
	PasteText(ctx context.Context, session, text string) (ok bool, err error)
}

//go:embed page.html
var pageHTML string

var pageTmpl = template.Must(template.New("page").Parse(pageHTML))

// handler routes the drop page, its upload endpoint and the ping.
type handler struct {
	tasks    Tasks
	typer    Typer
	version  string
	usedPath string
	hosts    []string // Host header names answered, any port
	maxBytes int64
	now      func() time.Time

	mu       sync.Mutex
	inFlight map[string]bool // temp files of uploads still running
}

// NewHandler returns the upload server's handler. Anything unknown or
// unauthorized gets the same 404; each page load writes the usedPath marker.
// Only loopback names and urlBase's host are answered, so DNS rebinding fails.
func NewHandler(tasks Tasks, typer Typer, version, usedPath, urlBase string) http.Handler {
	return &handler{
		tasks: tasks, typer: typer, version: version, usedPath: usedPath, hosts: allowedHosts(urlBase),
		maxBytes: maxRequestBytes, now: time.Now, inFlight: map[string]bool{},
	}
}

// allowedHosts is the loopback names plus urlBase's host, normalized.
func allowedHosts(urlBase string) []string {
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if u, err := url.Parse(urlBase); err == nil && u.Hostname() != "" {
		hosts = append(hosts, normalHost(u.Hostname()))
	}
	return hosts
}

// hostAllowed reports whether r's Host header names one of h.hosts, any port.
func (h *handler) hostAllowed(r *http.Request) bool {
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return slices.Contains(h.hosts, normalHost(host))
}

// normalHost lowercases a host name and drops IPv6 brackets and a trailing
// dot, so both sides of the Host check compare alike.
func normalHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
}

// Link spells a task's upload link under base, the laptop side of the forward.
func Link(base, slug, token string) string {
	return base + "/u/" + slug + "/" + token
}

// ServeHTTP dispatches on method and path.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !h.hostAllowed(r) {
		http.Error(w, forbiddenHostText, http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == PingPath {
		w.Header().Set(VersionHeader, h.version)
		_, _ = io.WriteString(w, h.version)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "u":
		h.withTask(w, parts[1], parts[2], h.servePage)
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "u" && parts[3] == "files":
		h.withTask(w, parts[1], parts[2], func(w http.ResponseWriter, t Task) { h.serveUpload(w, r, t) })
	default:
		notFound(w)
	}
}

// withTask runs next for slug's task when token matches, else answers 404.
func (h *handler) withTask(w http.ResponseWriter, slug, token string, next func(http.ResponseWriter, Task)) {
	if slug == "" || token == "" {
		notFound(w)
		return
	}
	t, found, err := h.tasks.Lookup(slug)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if !found || t.Token == "" || subtle.ConstantTimeCompare([]byte(t.Token), []byte(token)) != 1 {
		notFound(w)
		return
	}
	next(w, t)
}

// notFound answers a 404 with a line a browser shows for a bad or stale link.
func notFound(w http.ResponseWriter) {
	http.Error(w, notFoundText, http.StatusNotFound)
}

// servePage renders the drop page and records that a link has been used.
func (h *handler) servePage(w http.ResponseWriter, t Task) {
	_ = os.WriteFile(h.usedPath, nil, 0o600)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = pageTmpl.Execute(w, struct {
		Name, Slug string
		MaxBytes   int64
	}{t.Name, t.Slug, h.maxBytes})
}
