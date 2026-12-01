package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
)

const (
	testSlug    = "misty-rabbit"
	testToken   = "tok-abc"
	testVersion = "v1.2.3"
	testURLBase = "http://Uploads.Test:9000"
)

type fakeTasks struct {
	tasks map[string]Task
	err   error
}

func (f fakeTasks) Lookup(slug string) (Task, bool, error) {
	if f.err != nil {
		return Task{}, false, f.err
	}
	t, ok := f.tasks[slug]
	return t, ok, nil
}

type fakeTyper struct {
	ok    bool
	err   error
	calls []typeCall
}

type typeCall struct{ session, text string }

func (f *fakeTyper) PasteText(_ context.Context, session, text string) (bool, error) {
	f.calls = append(f.calls, typeCall{session, text})
	return f.ok, f.err
}

// fixture builds a handler over one task with its uploads dir in a temp dir.
func fixture(t *testing.T, mutate func(*Task)) (*handler, *fakeTyper, Task) {
	t.Helper()
	root := t.TempDir()
	task := Task{Slug: testSlug, Name: "Misty rabbit", Token: testToken, Session: "bosun/" + testSlug, UploadDir: filepath.Join(root, ".uploads")}
	if mutate != nil {
		mutate(&task)
	}
	typer := &fakeTyper{ok: true}
	h := NewHandler(fakeTasks{tasks: map[string]Task{testSlug: task}}, typer, testVersion, filepath.Join(root, "upload-used"), testURLBase).(*handler)
	h.now = func() time.Time { return time.Date(2026, 9, 29, 13, 4, 5, 0, time.UTC) }
	return h, typer, task
}

// filePart is one multipart part. A non-empty disposition replaces the one
// built from name.
type filePart struct {
	name, contentType, body, disposition string
}

// multipartBody encodes parts as the drop page would send them.
func multipartBody(t *testing.T, parts ...filePart) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+p.name+`"`)
		if p.disposition != "" {
			hdr.Set("Content-Disposition", p.disposition)
		}
		if p.contentType != "" {
			hdr.Set("Content-Type", p.contentType)
		}
		w, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, p.body)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func post(t *testing.T, h http.Handler, path string, parts ...filePart) *httptest.ResponseRecorder {
	t.Helper()
	body, ctype := multipartBody(t, parts...)
	req := newRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// newRequest is a request for path as the browser sends it through the default forward.
func newRequest(method, path string, body io.Reader) *http.Request {
	return httptest.NewRequest(method, "http://localhost:7780"+path, body)
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, newRequest(http.MethodGet, path, nil))
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) uploadResponse {
	t.Helper()
	var resp uploadResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return resp
}

// dirEntries lists an uploads dir, nil when it does not exist.
func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestBadLinksAnswer404AndWriteNothing(t *testing.T) {
	pagePath := "/u/" + testSlug + "/" + testToken
	cases := []struct {
		name   string
		method string
		path   string
		mutate func(*Task)
	}{
		{"wrong token page", http.MethodGet, "/u/" + testSlug + "/nope", nil},
		{"wrong token upload", http.MethodPost, "/u/" + testSlug + "/nope/files", nil},
		{"token prefix", http.MethodGet, "/u/" + testSlug + "/tok", nil},
		{"wrong slug", http.MethodGet, "/u/other/" + testToken, nil},
		{"empty token", http.MethodGet, "/u/" + testSlug + "/", nil},
		{"task has no token", http.MethodGet, pagePath, func(t *Task) { t.Token = "" }},
		{"task has no token upload", http.MethodPost, pagePath + "/files", func(t *Task) { t.Token = "" }},
		{"extra segment", http.MethodGet, pagePath + "/extra", nil},
		{"post to page", http.MethodPost, pagePath, nil},
		{"get files", http.MethodGet, pagePath + "/files", nil},
		{"root", http.MethodGet, "/", nil},
		{"post ping", http.MethodPost, "/ping", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, typer, task := fixture(t, tc.mutate)
			var rec *httptest.ResponseRecorder
			if tc.method == http.MethodPost {
				rec = post(t, h, tc.path, filePart{name: "a.txt", body: "hi"})
			} else {
				rec = get(h, tc.path)
			}
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", rec.Code)
			}
			assertNotFound(t, rec)
			if got := dirEntries(t, task.UploadDir); got != nil {
				t.Errorf("uploads dir holds %v, want nothing", got)
			}
			if _, err := os.Stat(h.usedPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("used marker written: %v", err)
			}
			if len(typer.calls) != 0 {
				t.Errorf("typed %v", typer.calls)
			}
		})
	}
}

// assertNotFound checks rec is the 404 every bad link gets.
func assertNotFound(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != notFoundText {
		t.Errorf("body = %q, want %q", got, notFoundText)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain", got)
	}
}

func TestLookupErrorIs500(t *testing.T) {
	h := NewHandler(fakeTasks{err: errors.New("disk")}, &fakeTyper{}, testVersion, filepath.Join(t.TempDir(), "used"), testURLBase)
	rec := get(h, "/u/"+testSlug+"/"+testToken)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestPingAloneCarriesVersionHeader(t *testing.T) {
	h, _, _ := fixture(t, nil)
	rec := get(h, "/ping")
	if rec.Code != http.StatusOK || rec.Body.String() != testVersion {
		t.Fatalf("ping = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(VersionHeader); got != testVersion {
		t.Errorf("ping %s = %q, want %q", VersionHeader, got, testVersion)
	}
	for _, path := range []string{"/nope", "/u/" + testSlug + "/nope", "/u/" + testSlug + "/" + testToken} {
		if got := get(h, path).Header().Get(VersionHeader); got != "" {
			t.Errorf("%s: %s = %q, want none", path, VersionHeader, got)
		}
	}
}

// A page on another name that rebinds to the forward must reach nothing.
func TestOnlyLoopbackAndTheConfiguredHostAreAnswered(t *testing.T) {
	h, _, _ := fixture(t, nil)
	for host, want := range map[string]int{
		"localhost":           http.StatusOK,
		"localhost:7780":      http.StatusOK,
		"LOCALHOST.:7780":     http.StatusOK,
		"127.0.0.1:7780":      http.StatusOK,
		"[::1]:7780":          http.StatusOK,
		"[::1]":               http.StatusOK,
		"uploads.test:9000":   http.StatusOK,
		"uploads.test:1":      http.StatusOK,
		"evil.example":        http.StatusForbidden,
		"evil.example:7780":   http.StatusForbidden,
		"localhost.evil:7780": http.StatusForbidden,
		"127.0.0.2:7780":      http.StatusForbidden,
		"":                    http.StatusForbidden,
	} {
		for _, path := range []string{"/ping", "/u/" + testSlug + "/" + testToken} {
			req := newRequest(http.MethodGet, path, nil)
			req.Host = host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("Host %q %s = %d, want %d", host, path, rec.Code, want)
			}
			if want == http.StatusForbidden && rec.Header().Get(VersionHeader) != "" {
				t.Errorf("Host %q %s carries the build id", host, path)
			}
		}
	}
}

// A fully qualified upload_url_base host still matches its own Host headers.
func TestConfiguredHostWithTrailingDotIsAnswered(t *testing.T) {
	h := NewHandler(fakeTasks{}, &fakeTyper{}, testVersion, filepath.Join(t.TempDir(), "used"), "https://Box.Example.com./")
	for _, host := range []string{"box.example.com", "box.example.com.", "BOX.example.com.:7780"} {
		req := newRequest(http.MethodGet, PingPath, nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("Host %q = %d, want %d", host, rec.Code, http.StatusOK)
		}
	}
}

func TestPageEscapesTaskTextAndMarksUsed(t *testing.T) {
	h, _, task := fixture(t, func(t *Task) { t.Name = "<script>alert(1)</script>" })
	rec := get(h, "/u/"+testSlug+"/"+testToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert(1)") {
		t.Error("page carries the name unescaped")
	}
	if !strings.Contains(body, "<title>&lt;script&gt;alert(1)&lt;/script&gt;</title>") {
		t.Error("page title is not the escaped name")
	}
	if !strings.Contains(body, testSlug) {
		t.Error("page does not show the slug")
	}
	info, err := os.Stat(h.usedPath)
	if err != nil {
		t.Fatalf("marker: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("marker mode = %v", info.Mode().Perm())
	}
	if _, err := os.Stat(task.UploadDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("page load touched the uploads dir: %v", err)
	}
}

func TestUploadCleansNames(t *testing.T) {
	cases := []struct {
		name string
		part filePart
		want string
	}{
		{"plain", filePart{name: "shot.png"}, "shot.png"},
		{"parent dirs", filePart{name: "../../etc/passwd"}, "passwd"},
		{"backslash", filePart{name: `..\x`}, "x"},
		{"windows path", filePart{name: `C:\Users\me\notes.txt`}, "notes.txt"},
		{"dotfile", filePart{name: ".bashrc"}, "bashrc"},
		{"only dots", filePart{name: ".."}, "upload"},
		{"control chars", filePart{disposition: `form-data; name="file"; filename*=UTF-8''a%01b%7Fc%0A.txt`}, "abc.txt"},
		{"spaces only", filePart{name: "   "}, "upload"},
		{"format chars", filePart{disposition: `form-data; name="file"; filename*=UTF-8''a%E2%80%AEb%E2%80%8Bc%EF%BB%BF.txt`}, "abc.txt"},
		{"long cjk", filePart{name: strings.Repeat("界", 90) + ".png"}, strings.Repeat("界", 82) + ".png"},
		{"cut mid-rune", filePart{name: "a" + strings.Repeat("界", 90) + ".png"}, "a" + strings.Repeat("界", 81) + ".png"},
		{"long extension", filePart{name: "a." + strings.Repeat("b", 300)}, "a." + strings.Repeat("b", 248)},
		{"pasted png", filePart{name: "", contentType: "image/png"}, "paste-20260929-130405.png"},
		{"pasted jpeg", filePart{name: "", contentType: "image/jpeg"}, "paste-20260929-130405.jpg"},
		{"pasted blob", filePart{name: "", contentType: "application/octet-stream"}, "paste-20260929-130405"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _, task := fixture(t, nil)
			tc.part.body = "data"
			rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", tc.part)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			resp := decode(t, rec)
			want := filepath.Join(task.UploadDir, tc.want)
			if len(resp.Files) != 1 || resp.Files[0].Name != tc.want || resp.Files[0].Path != want || resp.Files[0].Size != 4 {
				t.Fatalf("files = %+v, want %s", resp.Files, want)
			}
			data, err := os.ReadFile(want)
			if err != nil || string(data) != "data" {
				t.Fatalf("saved file = %q, %v", data, err)
			}
			info, _ := os.Stat(want)
			if info.Mode().Perm() != 0o600 {
				t.Errorf("mode = %v", info.Mode().Perm())
			}
			if dir, _ := os.Stat(task.UploadDir); dir.Mode().Perm() != 0o700 {
				t.Errorf("uploads dir mode = %v", dir.Mode().Perm())
			}
			if got := dirEntries(t, task.UploadDir); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("uploads dir = %v", got)
			}
		})
	}
}

func TestUploadNumbersTakenNames(t *testing.T) {
	h, _, task := fixture(t, nil)
	path := "/u/" + testSlug + "/" + testToken + "/files"
	post(t, h, path, filePart{name: "a.png", body: "1"})
	resp := decode(t, post(t, h, path, filePart{name: "a.png", body: "2"}, filePart{name: "a.png", body: "3"}))
	var names []string
	for _, f := range resp.Files {
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{"a-1.png", "a-2.png"}) {
		t.Fatalf("names = %v", names)
	}
	for name, body := range map[string]string{"a.png": "1", "a-1.png": "2", "a-2.png": "3"} {
		data, _ := os.ReadFile(filepath.Join(task.UploadDir, name))
		if string(data) != body {
			t.Errorf("%s = %q, want %q", name, data, body)
		}
	}
}

func TestUploadTypesOneQuotedLine(t *testing.T) {
	h, typer, task := fixture(t, func(t *Task) { t.UploadDir = filepath.Join(filepath.Dir(t.UploadDir), "task dir") })
	rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files",
		filePart{name: "it's here.png", body: "x"},
		filePart{name: "plain.txt", body: "y"})
	resp := decode(t, rec)
	if !resp.Typed || resp.Error != "" {
		t.Fatalf("resp = %+v", resp)
	}
	dir := task.UploadDir
	want := "'" + dir + `/it'\''s here.png' '` + dir + "/plain.txt' "
	if len(typer.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(typer.calls))
	}
	call := typer.calls[0]
	if call.session != task.Session || call.text != want {
		t.Errorf("typed %q into %q, want %q into %q", call.text, call.session, want, task.Session)
	}
	if strings.ContainsAny(call.text, "\r\n") {
		t.Error("typed text carries an Enter")
	}
}

func TestTypedLine(t *testing.T) {
	if got, want := typedLine([]string{"/a/b c.png", "/a/d.txt"}), "'/a/b c.png' /a/d.txt "; got != want {
		t.Errorf("typedLine = %q, want %q", got, want)
	}
}

func TestUploadWithoutAgentStillSaves(t *testing.T) {
	cases := []struct {
		name      string
		ok        bool
		err       error
		wantError string
	}{
		{"session gone", false, nil, ""},
		{"typer fails", true, errors.New("tmux broke"), "tmux broke"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, typer, task := fixture(t, nil)
			typer.ok, typer.err = tc.ok, tc.err
			rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", filePart{name: "a.txt", body: "x"})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			resp := decode(t, rec)
			if resp.Typed || resp.Error != tc.wantError || len(resp.Files) != 1 {
				t.Errorf("resp = %+v", resp)
			}
			if _, err := os.Stat(filepath.Join(task.UploadDir, "a.txt")); err != nil {
				t.Errorf("file not saved: %v", err)
			}
		})
	}
}

func TestUploadPastCapIs413AndLeavesNothing(t *testing.T) {
	h, typer, task := fixture(t, nil)
	h.maxBytes = 1024
	rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files",
		filePart{name: "small.txt", body: "fits"},
		filePart{name: "big.bin", body: strings.Repeat("x", 1024+formOverhead)})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if got := dirEntries(t, task.UploadDir); len(got) != 0 {
		t.Errorf("uploads dir holds %v", got)
	}
	if len(typer.calls) != 0 {
		t.Errorf("typed %v", typer.calls)
	}
}

func TestUploadWithNoFilesIs400(t *testing.T) {
	h, typer, _ := fixture(t, nil)
	rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if len(typer.calls) != 0 {
		t.Errorf("typed %v", typer.calls)
	}
}

func TestMalformedUploadIs400(t *testing.T) {
	h, _, task := fixture(t, nil)
	rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", filePart{name: "a\x01.txt", body: "x"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := dirEntries(t, task.UploadDir); len(got) != 0 {
		t.Errorf("uploads dir holds %v", got)
	}
}

func TestUploadFitsANameAtTheLimitTwice(t *testing.T) {
	h, _, task := fixture(t, nil)
	name := strings.Repeat("a", 251) + ".txt"
	path := "/u/" + testSlug + "/" + testToken + "/files"
	for range 2 {
		if rec := post(t, h, path, filePart{name: name, body: "x"}); rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
	}
	got := dirEntries(t, task.UploadDir)
	if len(got) != 2 {
		t.Fatalf("uploads dir = %v, want 2 files", got)
	}
	for _, n := range got {
		if len(n) > 255 || !strings.HasSuffix(n, ".txt") {
			t.Errorf("name %q (%d bytes)", n, len(n))
		}
	}
}

func TestUploadAcceptsAFileAtTheCap(t *testing.T) {
	h, _, _ := fixture(t, nil)
	h.maxBytes = 1024
	rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", filePart{name: "a.bin", body: strings.Repeat("x", 1024)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestUploadSavesOnlyFileParts(t *testing.T) {
	note := filePart{disposition: `form-data; name="note"`, body: "hi"}
	cases := []struct {
		name   string
		parts  []filePart
		status int
		want   []string
	}{
		{"field beside a file", []filePart{note, {name: "a.txt", body: "x"}}, http.StatusOK, []string{"a.txt"}},
		{"field only", []filePart{note}, http.StatusBadRequest, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _, task := fixture(t, nil)
			rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", tc.parts...)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := dirEntries(t, task.UploadDir); !slices.Equal(got, tc.want) {
				t.Errorf("uploads dir = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUploadCapsFilesPerRequest(t *testing.T) {
	cases := []struct {
		files  int
		status int
	}{
		{maxFiles, http.StatusOK},
		{maxFiles + 1, http.StatusBadRequest},
	}
	for _, tc := range cases {
		h, typer, task := fixture(t, nil)
		parts := make([]filePart, tc.files)
		for i := range parts {
			parts[i] = filePart{name: "a.txt", body: "x"}
		}
		rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", parts...)
		if rec.Code != tc.status {
			t.Fatalf("%d files: status = %d, want %d", tc.files, rec.Code, tc.status)
		}
		if tc.status != http.StatusOK && (len(dirEntries(t, task.UploadDir)) != 0 || len(typer.calls) != 0) {
			t.Errorf("%d files: saved %v, typed %v", tc.files, dirEntries(t, task.UploadDir), typer.calls)
		}
	}
}

func TestUploadForARemovedTaskIs404AndCreatesNothing(t *testing.T) {
	h, typer, task := fixture(t, func(t *Task) {
		t.UploadDir = filepath.Join(filepath.Dir(t.UploadDir), "gone", ".uploads")
	})
	rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", filePart{name: "a.txt", body: "x"})
	assertNotFound(t, rec)
	if _, err := os.Stat(filepath.Dir(task.UploadDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("task dir recreated: %v", err)
	}
	if len(typer.calls) != 0 {
		t.Errorf("typed %v", typer.calls)
	}
}

// onRead calls fn once, before the wrapped reader's first read.
type onRead struct {
	r  io.Reader
	fn func()
}

func (o *onRead) Read(p []byte) (int, error) {
	if o.fn != nil {
		o.fn()
		o.fn = nil
	}
	return o.r.Read(p)
}

// An upload whose task dir is removed as the body arrives gets a 404.
func TestUploadForATaskRemovedMidUploadIs404(t *testing.T) {
	h, typer, task := fixture(t, func(t *Task) {
		t.UploadDir = filepath.Join(filepath.Dir(t.UploadDir), "task", ".uploads")
	})
	taskDir := filepath.Dir(task.UploadDir)
	if err := os.Mkdir(taskDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body, ctype := multipartBody(t, filePart{name: "a.txt", body: "x"})
	req := newRequest(http.MethodPost, "/u/"+testSlug+"/"+testToken+"/files",
		&onRead{r: body, fn: func() { _ = os.RemoveAll(taskDir) }})
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertNotFound(t, rec)
	if len(typer.calls) != 0 {
		t.Errorf("typed %v", typer.calls)
	}
}

func TestUploadSweepsStaleTempFiles(t *testing.T) {
	h, _, task := fixture(t, nil)
	if err := os.Mkdir(task.UploadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ages := map[string]time.Duration{
		tempPrefix + "old":    tempMaxAge + time.Minute,
		tempPrefix + "recent": tempMaxAge - time.Minute,
		"kept.txt":            tempMaxAge + time.Minute,
	}
	for name, age := range ages {
		path := filepath.Join(task.UploadDir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := h.now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if rec := post(t, h, "/u/"+testSlug+"/"+testToken+"/files", filePart{name: "a.txt", body: "x"}); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	want := []string{tempPrefix + "recent", "a.txt", "kept.txt"}
	if got := dirEntries(t, task.UploadDir); !slices.Equal(got, want) {
		t.Errorf("uploads dir = %v, want %v", got, want)
	}
}

// The sweep keeps a stalled upload's temp file while it is held mid-part past tempMaxAge.
func TestSweepKeepsAStalledUploadsTempFile(t *testing.T) {
	h, _, task := fixture(t, nil)
	h.now = func() time.Time { return time.Now().Add(tempMaxAge + time.Hour) }
	body, ctype := multipartBody(t, filePart{name: "a.txt", body: "stalled"})
	head := body.Next(body.Len() - 20)
	pr, pw := io.Pipe()
	req := newRequest(http.MethodPost, "/u/"+testSlug+"/"+testToken+"/files", pr)
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, req)
	}()
	if _, err := pw.Write(head); err != nil {
		t.Fatal(err)
	}

	var temp string
	testutil.WaitUntil(t, 5*time.Second, "no temp file appeared", func() bool {
		for _, name := range dirEntries(t, task.UploadDir) {
			if strings.HasPrefix(name, tempPrefix) {
				temp = name
			}
		}
		return temp != ""
	})
	h.sweep(task.UploadDir)
	if _, err := os.Stat(filepath.Join(task.UploadDir, temp)); err != nil {
		t.Errorf("sweep removed a running upload's temp file: %v", err)
	}

	_, _ = pw.Write(body.Bytes())
	_ = pw.Close()
	<-done
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if data, _ := os.ReadFile(filepath.Join(task.UploadDir, "a.txt")); string(data) != "stalled" {
		t.Errorf("saved %q, want the whole upload", data)
	}
	if len(h.inFlight) != 0 {
		t.Errorf("inFlight = %v after the upload, want empty", h.inFlight)
	}
}

func TestPageCarriesTheSizeCap(t *testing.T) {
	h, _, _ := fixture(t, nil)
	body := strings.Join(strings.Fields(get(h, "/u/"+testSlug+"/"+testToken).Body.String()), " ")
	if !strings.Contains(body, "const maxBytes = "+strconv.Itoa(maxRequestBytes)+" ;") {
		t.Error("page does not carry maxRequestBytes")
	}
}

func TestEnsureDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".uploads")
	for range 2 {
		if err := EnsureDir(dir); err != nil {
			t.Fatalf("EnsureDir = %v", err)
		}
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("dir = %v, %v, want an owner-only directory", info, err)
	}

	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, dangling} {
		if err := EnsureDir(path); err == nil {
			t.Errorf("EnsureDir(%s) = nil, want an error", filepath.Base(path))
		}
	}

	gone := filepath.Join(root, "gone", ".uploads")
	if err := EnsureDir(gone); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("EnsureDir under a missing task dir = %v, want ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Dir(gone)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("task dir recreated: %v", err)
	}
}
