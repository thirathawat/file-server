package files

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thirathawat/file-server/internal/http1"
)

// modified has a part of a second, which times in fields don't have.
var modified = time.Date(2026, time.May, 4, 3, 2, 1, 999_000, time.UTC)

const (
	modifiedText = "Mon, 04 May 2026 03:02:01 GMT"
	earlierText  = "Mon, 04 May 2026 03:02:00 GMT"
	laterText    = "Mon, 04 May 2026 03:02:02 GMT"
)

// writeFileAt writes a file and sets the time of its last change.
func writeFileAt(t *testing.T, changed time.Time, content string, path ...string) {
	t.Helper()
	writeFile(t, content, path...)
	if err := os.Chtimes(filepath.Join(path...), changed, changed); err != nil {
		t.Fatal(err)
	}
}

// etag returns the entity tag of the file at path.
func etag(t *testing.T, directory *Directory, path string) string {
	t.Helper()
	resp := directory.Respond(request("HEAD", path))
	content(t, resp)
	return resp.Header.Get("ETag")
}

func TestDescribesVersion(t *testing.T) {
	directory, dir := share(t)
	writeFileAt(t, modified, "hello", dir, "file")
	original := etag(t, directory, "/file")
	if len(original) < 3 || original[0] != '"' || original[len(original)-1] != '"' {
		t.Errorf("ETag = %q, want a quoted string", original)
	}
	resp := directory.Respond(request("GET", "/file"))
	content(t, resp)
	if got := resp.Header.Get("Last-Modified"); got != modifiedText {
		t.Errorf("Last-Modified = %q, want %q", got, modifiedText)
	}

	writeFileAt(t, modified, "hello, world", dir, "file")
	if got := etag(t, directory, "/file"); got == original {
		t.Errorf("ETag = %q after the size changed, want another one", got)
	}
	writeFileAt(t, modified.Add(time.Microsecond), "HELLO", dir, "file")
	if got := etag(t, directory, "/file"); got == original {
		t.Errorf("ETag = %q after the time changed, want another one", got)
	}
}

func TestDoesNotSendFutureTime(t *testing.T) {
	directory, dir := share(t)
	writeFileAt(t, time.Now().Add(time.Hour), "hello", dir, "file")
	resp := directory.Respond(request("GET", "/file"))
	content(t, resp)
	got, err := http1.ParseTime(resp.Header.Get("Last-Modified"))
	if err != nil || got.After(time.Now()) {
		t.Errorf("Last-Modified = %v, %v, want no later time than now", got, err)
	}
}

func TestConditions(t *testing.T) {
	directory, dir := share(t)
	writeFileAt(t, modified, "0123456789", dir, "digits")
	tag := etag(t, directory, "/digits")
	const ok, unchanged, failed = http1.StatusOK, http1.StatusNotModified, http1.StatusPreconditionFailed
	tests := []struct {
		name   string
		fields []string
		want   http1.Status
	}{
		{"same tag", []string{"If-None-Match", tag}, unchanged},
		{"weak tag", []string{"If-None-Match", "W/" + tag}, unchanged},
		{"tag in list", []string{"If-None-Match", `"a", ` + tag + ` , "b"`}, unchanged},
		{"tag in second field", []string{"If-None-Match", `"a"`, "If-None-Match", tag}, unchanged},
		{"any tag", []string{"If-None-Match", "*"}, unchanged},
		{"other tag", []string{"If-None-Match", `"a"`}, ok},
		{"other tag with a star in it", []string{"If-None-Match", `"a,*,b"`}, ok},
		{"other tag and same time", []string{"If-None-Match", `"a"`, "If-Modified-Since", modifiedText}, ok},
		{"same time", []string{"If-Modified-Since", modifiedText}, unchanged},
		{"later time", []string{"If-Modified-Since", laterText}, unchanged},
		{"earlier time", []string{"If-Modified-Since", earlierText}, ok},
		{"invalid time", []string{"If-Modified-Since", "yesterday"}, ok},
		{"two times", []string{"If-Modified-Since", modifiedText, "If-Modified-Since", modifiedText}, ok},
		{"unmodified since two times", []string{"If-Unmodified-Since", earlierText, "If-Unmodified-Since", earlierText}, ok},
		{"required tag", []string{"If-Match", tag}, ok},
		{"any required tag", []string{"If-Match", "*"}, ok},
		{"other required tag", []string{"If-Match", `"a"`}, failed},
		{"required tag in second field", []string{"If-Match", `"a"`, "If-Match", tag}, ok},
		{"other required tag with a star in it", []string{"If-Match", `"a,*,b"`}, failed},
		{"weak required tag", []string{"If-Match", "W/" + tag}, failed},
		{"required tag and earlier time", []string{"If-Match", tag, "If-Unmodified-Since", earlierText}, ok},
		{"required tag and known tag", []string{"If-Match", tag, "If-None-Match", tag}, unchanged},
		{"unmodified since same time", []string{"If-Unmodified-Since", modifiedText}, ok},
		{"unmodified since earlier time", []string{"If-Unmodified-Since", earlierText}, failed},
		{"unmodified since invalid time", []string{"If-Unmodified-Since", "yesterday"}, ok},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, method := range []string{"GET", "HEAD"} {
				resp := directory.Respond(request(method, "/digits", test.fields...))
				content(t, resp)
				if resp.Status != test.want {
					t.Errorf("%s status = %s, want %s", method, resp.Status, test.want)
				}
				if resp.Status != unchanged {
					continue
				}
				if got := resp.Header.Get("ETag"); got != tag {
					t.Errorf("%s ETag = %q, want %q", method, got, tag)
				}
				if got := resp.Header.Get("Content-Type"); got != "" {
					t.Errorf("%s Content-Type = %q, want none without content", method, got)
				}
			}
		})
	}
}

func TestConditionsOfIndex(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "docs", "index.html")
	resp := directory.Respond(request("GET", "/docs/", "If-None-Match", etag(t, directory, "/docs/")))
	content(t, resp)
	if resp.Status != http1.StatusNotModified {
		t.Errorf("status = %s, want 304", resp.Status)
	}
}

func TestSendsRange(t *testing.T) {
	directory, dir := share(t)
	const all = "0123456789"
	writeFileAt(t, modified, all, dir, "digits")
	tag := etag(t, directory, "/digits")
	const ok, partial, invalid = http1.StatusOK, http1.StatusPartialContent, http1.StatusRangeNotSatisfiable
	tests := []struct {
		name         string
		fields       []string
		status       http1.Status
		contentRange string
		content      string // Not checked for an invalid range.
	}{
		{"first byte", []string{"Range", "bytes=0-0"}, partial, "bytes 0-0/10", "0"},
		{"middle", []string{"Range", "Bytes=2-4"}, partial, "bytes 2-4/10", "234"},
		{"rest", []string{"Range", "bytes=7-"}, partial, "bytes 7-9/10", "789"},
		{"end after file", []string{"Range", "bytes=7-99"}, partial, "bytes 7-9/10", "789"},
		{"last bytes", []string{"Range", "bytes=-3"}, partial, "bytes 7-9/10", "789"},
		{"more last bytes than the file has", []string{"Range", "bytes=-99"}, partial, "bytes 0-9/10", all},
		{"after file", []string{"Range", "bytes=10-"}, invalid, "bytes */10", ""},
		{"no last bytes", []string{"Range", "bytes=-0"}, invalid, "bytes */10", ""},
		{"backward", []string{"Range", "bytes=4-2"}, ok, "", all},
		{"several", []string{"Range", "bytes=0-0,2-2"}, ok, "", all},
		{"several fields", []string{"Range", "bytes=0-0", "Range", "bytes=2-2"}, ok, "", all},
		{"other unit", []string{"Range", "lines=0-0"}, ok, "", all},
		{"no numbers", []string{"Range", "bytes=-"}, ok, "", all},
		{"sign", []string{"Range", "bytes=+1-2"}, ok, "", all},
		{"no dash", []string{"Range", "bytes=1"}, ok, "", all},
		{"huge", []string{"Range", "bytes=0-99999999999999999999"}, ok, "", all},
		{"same tag", []string{"Range", "bytes=0-0", "If-Range", tag}, partial, "bytes 0-0/10", "0"},
		{"other tag", []string{"Range", "bytes=0-0", "If-Range", `"a"`}, ok, "", all},
		{"two tags", []string{"Range", "bytes=0-0", "If-Range", tag, "If-Range", `"a"`}, ok, "", all},
		{"weak tag", []string{"Range", "bytes=0-0", "If-Range", "W/" + tag}, ok, "", all},
		// The file can change twice in the same second.
		{"same time", []string{"Range", "bytes=0-0", "If-Range", modifiedText}, ok, "", all},
		{"unchanged file", []string{"Range", "bytes=0-0", "If-None-Match", tag}, http1.StatusNotModified, "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp := directory.Respond(request("GET", "/digits", test.fields...))
			got := content(t, resp)
			if resp.Status != test.status {
				t.Errorf("status = %s, want %s", resp.Status, test.status)
			}
			if got := resp.Header.Get("Content-Range"); got != test.contentRange {
				t.Errorf("Content-Range = %q, want %q", got, test.contentRange)
			}
			if test.status != invalid && got != test.content {
				t.Errorf("content = %q, want %q", got, test.content)
			}
			if test.content != "" && resp.Content.Length() != int64(len(test.content)) {
				t.Errorf("length = %d, want %d", resp.Content.Length(), len(test.content))
			}
			if test.content != "" && resp.Header.Get("Accept-Ranges") != "bytes" {
				t.Errorf("Accept-Ranges = %q, want bytes", resp.Header.Get("Accept-Ranges"))
			}
		})
	}
}

func TestIgnoresRange(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "", dir, "empty")
	writeFile(t, "hello", dir, "file")
	tests := []struct{ method, path, value string }{
		{"GET", "/empty", "bytes=0-"},
		{"GET", "/empty", "bytes=-5"},
		{"HEAD", "/file", "bytes=0-0"}, // Ranges are only for GET.
	}
	for _, test := range tests {
		resp := directory.Respond(request(test.method, test.path, "Range", test.value))
		content(t, resp)
		if resp.Status != http1.StatusOK {
			t.Errorf("%s %s status = %s for %s, want 200", test.method, test.path, resp.Status, test.value)
		}
	}
}
