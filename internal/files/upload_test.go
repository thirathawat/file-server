package files

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/thirathawat/file-server/internal/http1"
)

// upload returns a request to store content. The client sends source, which can differ
// from content if the connection breaks. The fields are names and values in turn.
func upload(t *testing.T, path string, source io.Reader, length int, fields ...string) *http1.Request {
	t.Helper()
	head := fmt.Sprintf("PUT / HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", length)
	req, err := http1.NewReader(io.MultiReader(strings.NewReader(head), source)).ReadRequest()
	if err != nil {
		t.Fatal(err)
	}
	req.Path = path
	req.Header = textproto.MIMEHeader{}
	for i := 0; i < len(fields); i += 2 {
		req.Header.Add(fields[i], fields[i+1])
	}
	return req
}

func uploadText(t *testing.T, path, content string, fields ...string) *http1.Request {
	t.Helper()
	return upload(t, path, strings.NewReader(content), len(content), fields...)
}

// contents returns the content of each file in dir, under its path. A temporary file
// that remains shows up too.
func contents(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		content, err := os.ReadFile(filepath.Join(dir, path))
		found[path] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// respond answers req in the background. Then it closes body, so that the client can't
// wait forever for something to read the rest.
func respond(directory *Directory, req *http1.Request, body *io.PipeReader) <-chan *http1.Response {
	done := make(chan *http1.Response, 1)
	go func() {
		done <- directory.Respond(req)
		body.CloseWithError(errors.New("the server stopped reading"))
	}()
	return done
}

func TestStoresUpload(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "docs", "old")
	large := strings.Repeat("0123456789", 100_000)
	tests := []struct {
		path    string
		content string
		want    http1.Status
	}{
		{"/new", large, http1.StatusCreated},
		{"/ไทย และ space", "hello", http1.StatusCreated},
		{"/empty", "", http1.StatusCreated},
		{"/docs/new", "hello", http1.StatusCreated},
		{"/docs/old", large, http1.StatusNoContent},
		{"/docs/old", "short", http1.StatusNoContent},
	}
	want := map[string]string{}
	for _, test := range tests {
		req := uploadText(t, test.path, test.content)
		resp := directory.Respond(req)
		content(t, resp)
		if resp.Status != test.want {
			t.Errorf("PUT %s status = %s, want %s", test.path, resp.Status, test.want)
		}
		if !req.Body.IsRead() {
			t.Errorf("PUT %s didn't read the whole body", test.path)
		}
		want[strings.TrimPrefix(test.path, "/")] = test.content
	}
	if got := contents(t, dir); !maps.Equal(got, want) {
		t.Errorf("files = %.200q, want %.200q", got, want)
	}
}

func TestUploadSetsPermissions(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o022))
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "private")
	if err := os.Chmod(filepath.Join(dir, "private"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]fs.FileMode{"private": 0o600, "new": 0o644} {
		content(t, directory.Respond(uploadText(t, "/"+name, "hello")))
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode(); got != want {
			t.Errorf("mode of %s = %s, want %s", name, got, want)
		}
	}
}

func TestUploadKeepsPermissionsThatChangeMeanwhile(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "file")
	r, w := io.Pipe()
	done := respond(directory, upload(t, "/file", r, 5), r)
	if _, err := io.WriteString(w, "hell"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "o"); err != nil {
		t.Fatal(err)
	}
	content(t, <-done)
	info, err := os.Stat(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 5 || info.Mode() != 0o600 {
		t.Errorf("file has %d bytes and mode %s, want the new content and the private mode", info.Size(), info.Mode())
	}
}

func TestUploadToPrivateFileIsPrivate(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "file")
	if err := os.Chmod(filepath.Join(dir, "file"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	done := respond(directory, upload(t, "/file", r, 5), r)
	if _, err := io.WriteString(w, "hell"); err != nil {
		t.Fatal(err)
	}
	temporary, err := filepath.Glob(filepath.Join(dir, ".upload-*"))
	if err != nil || len(temporary) != 1 {
		t.Fatalf("temporary files = %q, %v, want 1", temporary, err)
	}
	info, err := os.Stat(temporary[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode(); got != 0o600 {
		t.Errorf("mode of the temporary file = %s, want the private one", got)
	}
	if _, err := io.WriteString(w, "o"); err != nil {
		t.Fatal(err)
	}
	content(t, <-done)
}

func TestUploadReportsFileThatAppearsMeanwhile(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	r, w := io.Pipe()
	done := respond(directory, upload(t, "/file", r, 5), r)
	if _, err := io.WriteString(w, "hell"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, "other", dir, "file")
	if _, err := io.WriteString(w, "o"); err != nil {
		t.Fatal(err)
	}
	if resp := <-done; resp.Status != http1.StatusNoContent {
		t.Errorf("status = %s, want 204 for a replaced file", resp.Status)
	}
}

func TestRefusesUploadToOpenPipe(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	// Without a reader, opening the pipe already fails.
	reader, err := os.OpenFile(pipe, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()
	resp := directory.Respond(uploadText(t, "/pipe", "hello"))
	content(t, resp)
	if resp.Status != http1.StatusConflict {
		t.Errorf("status = %s, want 409", resp.Status)
	}
}

func TestRefusesUploadToRunningProgram(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux protects running programs")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatal(err)
	}
	directory, dir := shareWith(t, Writable)
	// Some systems have one program that chooses what to do by its name.
	path := filepath.Join(dir, "sleep")
	if err := os.WriteFile(path, program, 0o755); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), path, "60")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	// The end of the test's context kills the program.
	t.Cleanup(func() {
		if err := command.Wait(); err == nil {
			t.Error("the program ended before the test")
		}
	})
	resp := directory.Respond(uploadText(t, "/sleep", "hello"))
	content(t, resp)
	if resp.Status != http1.StatusConflict {
		t.Errorf("status = %s, want 409", resp.Status)
	}
}

func TestLogsTemporaryFileThatRemains(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can remove every file")
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	var log bytes.Buffer
	directory := New(root, Writable, slog.New(slog.NewTextHandler(&log, nil)))
	r, w := io.Pipe()
	done := respond(directory, upload(t, "/file", r, 5), r)
	if _, err := io.WriteString(w, "hell"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Error(err)
		}
	}()
	if _, err := io.WriteString(w, "o"); err != nil {
		t.Fatal(err)
	}
	if resp := <-done; resp.Status != http1.StatusForbidden {
		t.Errorf("status = %s, want 403", resp.Status)
	}
	if !strings.Contains(log.String(), ".upload-") {
		t.Errorf("log = %q, want the name of the temporary file", log.String())
	}
}

func TestUploadReplacesLink(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "target")
	if err := os.Symlink("target", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	content(t, directory.Respond(uploadText(t, "/link", "hello")))
	want := map[string]string{"target": "old", "link": "hello"}
	if got := contents(t, dir); !maps.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

func TestKeepsFileUntilUploadIsComplete(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "file")
	r, w := io.Pipe()
	req := upload(t, "/file", r, 10)
	done := respond(directory, req, r)
	if _, err := io.WriteString(w, "hello"); err != nil {
		t.Fatal(err)
	}
	if got := contents(t, dir)["file"]; got != "old" {
		t.Errorf("file = %q during the upload, want old", got)
	}
	if _, err := io.WriteString(w, "world"); err != nil {
		t.Fatal(err)
	}
	if resp := <-done; resp.Status != http1.StatusNoContent {
		t.Errorf("status = %s, want 204", resp.Status)
	}
	if got := contents(t, dir); !maps.Equal(got, map[string]string{"file": "helloworld"}) {
		t.Errorf("files = %q after the upload, want only the new content", got)
	}
}

func TestDropsBrokenUpload(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "file")
	want := map[string]string{"file": "old"}
	broken := strings.NewReader("PUT / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\nx\r\n")
	invalid, err := http1.NewReader(broken).ReadRequest()
	if err != nil {
		t.Fatal(err)
	}
	invalid.Path = "/file"
	tests := []struct {
		name string
		req  *http1.Request
		want http1.Status
	}{
		{"lost connection", upload(t, "/file", strings.NewReader("hell"), 5), http1.StatusRequestTimeout},
		{"lost connection for new file", upload(t, "/new", strings.NewReader("hell"), 5), http1.StatusRequestTimeout},
		{"silent client", upload(t, "/file", iotest.ErrReader(os.ErrDeadlineExceeded), 5), http1.StatusRequestTimeout},
		{"invalid chunk", invalid, http1.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp := directory.Respond(test.req)
			content(t, resp)
			if resp.Status != test.want {
				t.Errorf("status = %s, want %s", resp.Status, test.want)
			}
			if got := contents(t, dir); !maps.Equal(got, want) {
				t.Errorf("files = %q, want %q", got, want)
			}
		})
	}
}

func TestRefusesUpload(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	outside := t.TempDir()
	writeFile(t, "old", dir, "file")
	writeFile(t, "old", dir, "docs", "file")
	writeFile(t, "secret", outside, "secret")
	for name, target := range map[string]string{"outside": outside, "secret": filepath.Join(outside, "secret"), "link": "docs"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir) // The path of a socket must be short.
	socket, err := net.Listen("unix", "socket")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })

	want := contents(t, dir)
	const conflict = http1.StatusConflict
	tests := []struct {
		path   string
		fields []string
		want   http1.Status
	}{
		{"/", nil, conflict},
		{"/docs", nil, conflict},
		{"/docs/", nil, conflict},
		{"/link", nil, conflict},
		{"/new/", nil, conflict},
		{"/missing/file", nil, conflict},
		{"/file/new", nil, conflict},
		{"/../new", nil, conflict},
		{"/outside/new", nil, conflict},
		{"/secret", nil, conflict},
		{"/pipe", nil, conflict},
		{"/socket", nil, conflict},
		{"/" + strings.Repeat("a", 300), nil, conflict},
		// The body is only a part of the file.
		{"/file", []string{"Content-Range", "bytes 5-9/10"}, http1.StatusBadRequest},
	}
	for _, test := range tests {
		req := uploadText(t, test.path, "hello", test.fields...)
		resp := directory.Respond(req)
		content(t, resp)
		if resp.Status != test.want {
			t.Errorf("PUT %.50s status = %s, want %s", test.path, resp.Status, test.want)
		}
		if req.Body.IsRead() {
			t.Errorf("PUT %.50s read the body, want a response before the client sends it", test.path)
		}
	}
	if got := contents(t, dir); !maps.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
	if got := contents(t, outside); !maps.Equal(got, map[string]string{"secret": "secret"}) {
		t.Errorf("files outside = %q, want them unchanged", got)
	}
}

func TestForbidsUpload(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write every file")
	}
	directory, dir := shareWith(t, Writable)
	writeFile(t, "old", dir, "protected")
	writeFile(t, "old", dir, "docs", "file")
	for name, mode := range map[string]fs.FileMode{"protected": 0o444, "docs": 0o555} {
		path := filepath.Join(dir, name)
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(path, 0o755); err != nil {
				t.Error(err)
			}
		})
	}
	for _, path := range []string{"/protected", "/docs/new"} {
		if resp := directory.Respond(uploadText(t, path, "hello")); resp.Status != http1.StatusForbidden {
			t.Errorf("PUT %s status = %s, want 403", path, resp.Status)
		}
	}
	if got := contents(t, dir)["protected"]; got != "old" {
		t.Errorf("protected file = %q, want old", got)
	}
}

func TestUploadConditions(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFileAt(t, modified, "old", dir, "a.txt")
	tag := etag(t, directory, "/a.txt")
	resp := directory.Respond(request("GET", "/a.txt", "Accept-Encoding", "gzip"))
	content(t, resp)
	compressedTag := resp.Header.Get("ETag")
	const stored, created, failed = http1.StatusNoContent, http1.StatusCreated, http1.StatusPreconditionFailed
	tests := []struct {
		name   string
		path   string
		fields []string
		want   http1.Status
	}{
		{"same tag", "/a.txt", []string{"If-Match", tag}, stored},
		{"tag of the compressed file", "/a.txt", []string{"If-Match", compressedTag}, stored},
		{"other tag", "/a.txt", []string{"If-Match", `"a"`}, failed},
		{"any tag", "/a.txt", []string{"If-Match", "*"}, stored},
		{"any tag of missing file", "/new", []string{"If-Match", "*"}, failed},
		{"unmodified", "/a.txt", []string{"If-Unmodified-Since", modifiedText}, stored},
		{"modified", "/a.txt", []string{"If-Unmodified-Since", earlierText}, failed},
		{"known tag", "/a.txt", []string{"If-None-Match", tag}, failed},
		{"known tag of the compressed file", "/a.txt", []string{"If-None-Match", compressedTag}, failed},
		{"only if missing", "/a.txt", []string{"If-None-Match", "*"}, failed},
		{"missing", "/new", []string{"If-None-Match", "*"}, created},
		{"time that is only for reading", "/a.txt", []string{"If-Modified-Since", modifiedText}, stored},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writeFileAt(t, modified, "old", dir, "a.txt")
			req := uploadText(t, test.path, "hello", test.fields...)
			resp := directory.Respond(req)
			content(t, resp)
			if resp.Status != test.want {
				t.Errorf("status = %s, want %s", resp.Status, test.want)
			}
			if test.want == failed && (req.Body.IsRead() || contents(t, dir)["a.txt"] != "old") {
				t.Errorf("IsRead() = %t with files %q, want nothing read or stored", req.Body.IsRead(), contents(t, dir))
			}
			if err := os.Remove(filepath.Join(dir, "new")); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		})
	}
}

func TestUploadChecksConditionsAgainAtEnd(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	writeFileAt(t, modified, "old", dir, "file")
	r, w := io.Pipe()
	req := upload(t, "/file", r, 5, "If-Match", etag(t, directory, "/file"))
	done := respond(directory, req, r)
	if _, err := io.WriteString(w, "hell"); err != nil {
		t.Fatal(err)
	}
	writeFileAt(t, modified.Add(time.Second), "newer", dir, "file")
	if _, err := io.WriteString(w, "o"); err != nil {
		t.Fatal(err)
	}
	if resp := <-done; resp.Status != http1.StatusPreconditionFailed {
		t.Errorf("status = %s, want 412 after another change", resp.Status)
	}
	if got := contents(t, dir); !maps.Equal(got, map[string]string{"file": "newer"}) {
		t.Errorf("files = %q, want only the other change", got)
	}
}

func TestOnlyOneConditionalUploadWins(t *testing.T) {
	directory, dir := shareWith(t, Writable)
	statuses := make(chan http1.Status)
	const uploads = 20
	for range uploads {
		req := uploadText(t, "/file", "hello", "If-None-Match", "*")
		go func() { statuses <- directory.Respond(req).Status }()
	}
	created := 0
	for range uploads {
		if <-statuses == http1.StatusCreated {
			created++
		}
	}
	if created != 1 {
		t.Errorf("%d uploads created the file, want 1", created)
	}
	if got := contents(t, dir); !maps.Equal(got, map[string]string{"file": "hello"}) {
		t.Errorf("files = %q, want one file", got)
	}
}

func TestAllowsMethods(t *testing.T) {
	for access, want := range map[Access]string{ReadOnly: "GET, HEAD", Writable: "GET, HEAD, PUT"} {
		directory, _ := shareWith(t, access)
		resp := directory.Respond(request("DELETE", "/file"))
		if resp.Status != http1.StatusMethodNotAllowed || resp.Header.Get("Allow") != want {
			t.Errorf("DELETE = %s with Allow %q, want 405 with %q", resp.Status, resp.Header.Get("Allow"), want)
		}
		content(t, resp)
	}
}
