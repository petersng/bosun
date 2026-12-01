package upload

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/xexec"
)

// savedFile is one saved upload as the response reports it.
type savedFile struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// uploadResponse is the JSON answer to an upload.
type uploadResponse struct {
	Files []savedFile `json:"files"`
	Typed bool        `json:"typed"`
	Error string      `json:"error,omitempty"`
}

const (
	// formOverhead is room past maxBytes for the multipart framing.
	formOverhead = 64 << 10

	maxFiles = 100

	// maxNameBytes is the longest saved name, the usual file system limit.
	maxNameBytes = 255

	// suffixRoom is what claim may append: "-" and up to four digits.
	suffixRoom = 5

	// maxSuffix is the highest number claim appends, four digits.
	maxSuffix = 9999

	// maxExtBytes is the longest extension cleanName keeps whole.
	maxExtBytes = 16

	tempPrefix = ".upload-"

	// tempMaxAge is when a temp file is taken as left by a killed server.
	tempMaxAge = 10 * time.Minute
)

// pending is a part streamed to a temp file, waiting for its final name.
type pending struct {
	temp string
	name string
	size int64
}

// errBadRequest marks a request that is not a multipart upload with a file.
var errBadRequest = errors.New("bad upload request")

// EnsureDir creates the uploads directory dir, owner only, when missing. It
// never creates dir's parent, so a removed task's directory is never remade.
func EnsureDir(dir string) error {
	err := os.Mkdir(dir, 0o700)
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}

// serveUpload saves every file in a multipart request, pastes their paths
// into the agent pane, and answers with what was saved.
func (h *handler) serveUpload(w http.ResponseWriter, r *http.Request, t Task) {
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBytes+formOverhead)
	var files []savedFile
	err := EnsureDir(t.UploadDir)
	if err == nil {
		h.sweep(t.UploadDir)
		files, err = h.save(r, t.UploadDir)
	}
	var tooLarge *http.MaxBytesError
	switch {
	// A missing directory is a task removed before or during the upload.
	case errors.Is(err, fs.ErrNotExist):
		notFound(w)
		return
	case errors.As(err, &tooLarge):
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	case errors.Is(err, errBadRequest):
		w.WriteHeader(http.StatusBadRequest)
		return
	case err != nil:
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	resp := uploadResponse{Files: files}
	resp.Typed, err = h.typer.PasteText(r.Context(), t.Session, typedLine(paths))
	if err != nil {
		resp.Typed = false
		resp.Error = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// save streams every file part to a temp file in dir, then moves each to its
// final name. Nothing is left behind unless every part arrives whole.
func (h *handler) save(r *http.Request, dir string) ([]savedFile, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errBadRequest, err)
	}
	var parts []pending
	defer func() {
		for _, p := range parts {
			_ = os.Remove(p.temp)
			h.track(p.temp, false)
		}
	}()
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errBadRequest, err)
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		if len(parts) == maxFiles {
			_ = part.Close()
			return nil, fmt.Errorf("%w: over %d files", errBadRequest, maxFiles)
		}
		p, err := h.stream(part, dir)
		parts = append(parts, p)
		if err != nil {
			return nil, err
		}
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: no files", errBadRequest)
	}

	var saved []savedFile
	for _, p := range parts {
		path, err := claim(p.temp, dir, p.name)
		if err != nil {
			for _, s := range saved {
				_ = os.Remove(s.Path)
			}
			return nil, err
		}
		saved = append(saved, savedFile{Name: filepath.Base(path), Path: path, Size: p.size})
	}
	return saved, nil
}

// stream copies one part into a new temp file in dir. The returned pending
// names the temp file even on error, so the caller can remove it.
func (h *handler) stream(part *multipart.Part, dir string) (pending, error) {
	defer part.Close()
	var name string
	if fn := part.FileName(); fn == "" {
		name = "paste-" + h.now().Format("20060102-150405") + imageExt(part.Header.Get("Content-Type"))
	} else {
		name = cleanName(fn)
	}
	f, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return pending{}, err
	}
	h.track(f.Name(), true)
	p := pending{temp: f.Name(), name: name}
	p.size, err = io.Copy(f, part)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return p, err
}

// track records temp as an upload in flight, or drops it when done.
func (h *handler) track(temp string, running bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if running {
		h.inFlight[temp] = true
	} else {
		delete(h.inFlight, temp)
	}
}

// sweep removes temp files older than tempMaxAge, left by a killed server,
// keeping any whose upload is still running.
func (h *handler) sweep(dir string) {
	entries, _ := os.ReadDir(dir)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if !strings.HasPrefix(e.Name(), tempPrefix) || h.inFlight[path] {
			continue
		}
		if info, err := e.Info(); err == nil && h.now().Sub(info.ModTime()) > tempMaxAge {
			_ = os.Remove(path)
		}
	}
}

// claim hard-links temp into dir as name, or name-1, name-2 and so on when
// taken. Link never replaces a file, so racing uploads cannot clobber each other.
func claim(temp, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i <= maxSuffix; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d%s", stem, i, ext)
		}
		path := filepath.Join(dir, candidate)
		err := os.Link(temp, path)
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no free name for %s", name)
}

// typedLine is the agent pane text for saved paths: shell-quoted as needed,
// space separated, with a trailing space and never a newline.
func typedLine(paths []string) string {
	return xexec.ShellJoin(paths) + " "
}

// cleanName reduces an upload's name to a safe base name: no directory, no
// control characters, no leading dot, and room for claim's suffix.
func cleanName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = paths.DropRunes(name, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
	name = strings.TrimLeft(strings.TrimSpace(name), ".")
	if name == "" {
		return "upload"
	}
	return shorten(name, maxNameBytes-suffixRoom)
}

// shorten cuts name to at most limit bytes at a rune boundary, keeping an
// extension of up to maxExtBytes whole.
func shorten(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	ext := filepath.Ext(name)
	if len(ext) > maxExtBytes {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	n := limit - len(ext)
	for !utf8.RuneStart(stem[n]) {
		n--
	}
	return stem[:n] + ext
}

// imageExt is the extension for a pasted image's content type, or "".
func imageExt(contentType string) string {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch mediaType {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	}
	return ""
}
