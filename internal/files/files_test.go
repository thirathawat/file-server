package files

import (
	"bytes"
	"log/slog"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"

	"github.com/thirathawat/file-server/internal/http1"
)

// share returns a handler for a new directory, and the path of the directory.
func share(t *testing.T) (*Directory, string) {
	t.Helper()
	return shareWith(t, ReadOnly)
}

func shareWith(t *testing.T, access Access) (*Directory, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return New(root, access, slog.New(slog.DiscardHandler)), dir
}

func writeFile(t *testing.T, content string, path ...string) {
	t.Helper()
	name := filepath.Join(path...)
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// request returns a request without a body. The fields are names and values in turn.
func request(method, path string, fields ...string) *http1.Request {
	header := textproto.MIMEHeader{}
	for i := 0; i < len(fields); i += 2 {
		header.Add(fields[i], fields[i+1])
	}
	return &http1.Request{Method: method, Path: path, Header: header}
}

// content returns the content of a response, and closes it.
func content(t *testing.T, resp *http1.Response) string {
	t.Helper()
	if resp.Content == nil {
		return ""
	}
	var buf bytes.Buffer
	if _, err := resp.Content.WriteTo(&buf); err != nil {
		t.Errorf("WriteTo() error = %v", err)
	}
	if err := resp.Content.Close(); err != nil {
		t.Errorf("Close() error = %v", err)
	}
	return buf.String()
}

func TestSendsFile(t *testing.T) {
	directory, dir := share(t)
	large := strings.Repeat("0123456789", 100_000)
	tests := []struct {
		name        string
		content     string
		contentType string
	}{
		{"notes.txt", "hello", "text/plain; charset=utf-8"},
		{"empty.html", "", "text/html; charset=utf-8"},
		{"docs/deep/photo.png", large, "image/png"},
		{"ไทย และ space", "hello", "application/octet-stream"},
		{".env", "SECRET=1", "application/octet-stream"},
		{"..name", "dots", "application/octet-stream"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			writeFile(t, test.content, dir, test.name)
			for _, method := range []string{"GET", "HEAD"} {
				resp := directory.Respond(request(method, "/"+test.name))
				if resp.Status != http1.StatusOK {
					t.Fatalf("%s status = %s, want 200", method, resp.Status)
				}
				if got := resp.Content.Length(); got != int64(len(test.content)) {
					t.Errorf("%s length = %d, want %d", method, got, len(test.content))
				}
				if got := content(t, resp); got != test.content {
					t.Errorf("%s content = %.50q, want %.50q", method, got, test.content)
				}
				if got := resp.Header.Get("Content-Type"); got != test.contentType {
					t.Errorf("%s Content-Type = %q, want %q", method, got, test.contentType)
				}
			}
		})
	}
}

func TestSendsFileOfDeclaredLength(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "log")
	resp := directory.Respond(request("GET", "/log"))
	writeFile(t, "hello, and more", dir, "log")
	if got := content(t, resp); got != "hello" {
		t.Errorf("content = %q after the file grew, want hello", got)
	}
}

func TestDoesNotFindFile(t *testing.T) {
	directory, dir := share(t)
	outside := t.TempDir()
	writeFile(t, "secret", outside, "secret")
	writeFile(t, "hello", dir, "file")
	writeFile(t, "hello", dir, "docs", "file")
	for name, target := range map[string]string{
		"absolute": filepath.Join(outside, "secret"),
		"relative": filepath.Join("..", filepath.Base(outside), "secret"),
		"outside":  outside,
		"loop":     "loop",
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"/missing", "/file/", "/file/a", "//", "/.", "/./", "/docs//", "/missing/file", "//file", "/docs//file", "/./file", "/docs/../file",
		"/../" + filepath.Base(outside) + "/secret", "/..", "/" + strings.Repeat("a", 5000), "/a\x00b",
		"/absolute", "/relative", "/outside/secret", "/loop", "/pipe",
	}
	for _, path := range paths {
		resp := directory.Respond(request("GET", path))
		if resp.Status != http1.StatusNotFound {
			t.Errorf("GET %.50q status = %s, want 404", path, resp.Status)
		}
		content(t, resp)
	}
}

func TestDoesNotFindSocket(t *testing.T) {
	directory, dir := share(t)
	t.Chdir(dir) // The path of a socket must be short.
	for _, name := range []string{"socket", "index.html"} {
		socket, err := net.Listen("unix", name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { socket.Close() })
	}
	for _, path := range []string{"/socket", "/socket/"} {
		if resp := directory.Respond(request("GET", path)); resp.Status != http1.StatusNotFound {
			t.Errorf("GET %s status = %s, want 404", path, resp.Status)
		}
	}
	if resp := directory.Respond(request("GET", "/")); resp.Status != http1.StatusOK {
		t.Errorf("GET / status = %s, want a listing if index.html is a socket", resp.Status)
	}
}

func TestFollowsLinkInDirectory(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "docs", "file")
	if err := os.Symlink("docs/file", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if got := content(t, directory.Respond(request("GET", "/link"))); got != "hello" {
		t.Errorf("content = %q, want hello", got)
	}
}

func TestForbidsUnreadableFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read every file")
	}
	directory, dir := share(t)
	writeFile(t, "hello", dir, "private")
	if err := os.Chmod(filepath.Join(dir, "private"), 0); err != nil {
		t.Fatal(err)
	}
	if resp := directory.Respond(request("GET", "/private")); resp.Status != http1.StatusForbidden {
		t.Errorf("status = %s, want 403", resp.Status)
	}
}

func TestClosesFiles(t *testing.T) {
	// The garbage collector would close them too.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	directory, dir := share(t)
	writeFile(t, "hello", dir, "file")
	writeFile(t, "hello", dir, "docs", "index.html", "file")
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	requests := []*http1.Request{
		request("GET", "/file"),
		request("GET", "/file/"),
		request("GET", "/docs"),
		request("GET", "/docs/"),
		request("GET", "/pipe"),
		request("GET", "/file", "If-None-Match", "*"),
		request("GET", "/file", "If-Match", `"a"`),
		request("GET", "/file", "Range", "bytes=9-"),
	}
	before := countOpenFiles(t)
	for _, req := range requests {
		for range 20 {
			content(t, directory.Respond(req))
		}
	}
	if after := countOpenFiles(t); after > before+10 {
		t.Errorf("%d files are open after the requests, %d before", after, before)
	}
}

func countOpenFiles(t *testing.T) int {
	t.Helper()
	open, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(open)
}

func TestReportsBrokenDirectory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	resp := New(root, ReadOnly, slog.New(slog.NewTextHandler(&log, nil))).Respond(request("GET", "/file"))
	if resp.Status != http1.StatusInternalServerError {
		t.Errorf("status = %s, want 500", resp.Status)
	}
	if !strings.Contains(log.String(), "/file") {
		t.Errorf("log = %q, want the path of the request", log.String())
	}
}

func TestRejectsOtherMethods(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "file")
	for _, method := range []string{"POST", "PUT", "DELETE", "get"} {
		resp := directory.Respond(request(method, "/file"))
		if resp.Status != http1.StatusMethodNotAllowed {
			t.Errorf("%s status = %s, want 405", method, resp.Status)
		}
		if got := resp.Header.Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s Allow = %q, want GET, HEAD", method, got)
		}
	}
	if resp := directory.Respond(request("OPTIONS", "*")); resp.Status != http1.StatusMethodNotAllowed {
		t.Errorf("OPTIONS status = %s, want 405", resp.Status)
	}
}
