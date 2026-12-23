package files

import (
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/thirathawat/file-server/internal/http1"
)

var link = regexp.MustCompile(`<a href="([^"]*)">([^<]*)</a>`)

// links returns the text and the target of each link in a listing, in order. The
// targets are what a browser requests from the page at path.
func links(t *testing.T, path, page string) (names []string, targets []*url.URL) {
	t.Helper()
	for _, match := range link.FindAllStringSubmatch(page, -1) {
		target, err := (&url.URL{Path: path}).Parse(html.UnescapeString(match[1]))
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, html.UnescapeString(match[2]))
		targets = append(targets, target)
	}
	return names, targets
}

func TestListsDirectory(t *testing.T) {
	directory, dir := share(t)
	files := []string{
		"b.txt", "A.txt", ".hidden", "ไทย", "a b", "a&b <i>x", `"quoted"`, "what?#1", "100%", "%41",
		"javascript:alert(1)", "a:b",
	}
	for _, name := range files {
		writeFile(t, "content of "+name, dir, "docs", name)
	}
	writeFile(t, "", dir, "docs", "sub", "file")

	resp := directory.Respond(request("GET", "/docs/"))
	if resp.Status != http1.StatusOK || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("status = %s with Content-Type %q, want 200 with HTML", resp.Status, resp.Header.Get("Content-Type"))
	}
	names, targets := links(t, "/docs/", content(t, resp))
	want := slices.Sorted(slices.Values(append(files, "sub/")))
	if !slices.Equal(names, append([]string{"../"}, want...)) {
		t.Errorf("names = %q, want ../ and %q", names, want)
	}
	for i, target := range targets {
		path := target.Path
		if *target != (url.URL{Path: path, RawPath: target.RawPath}) {
			t.Errorf("link to %q leads to %q, want only a path", names[i], target)
		}
		if i == 0 || names[i] == "sub/" {
			if resp := directory.Respond(request("GET", path)); resp.Status != http1.StatusOK {
				t.Errorf("GET %q status = %s, want 200", path, resp.Status)
			}
			continue
		}
		if got := content(t, directory.Respond(request("GET", path))); got != "content of "+names[i] {
			t.Errorf("link to %q leads to %q", names[i], got)
		}
	}
}

func TestListsSharedDirectoryWithoutParent(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "file")
	page := content(t, directory.Respond(request("GET", "/")))
	if names, _ := links(t, "/", page); !slices.Equal(names, []string{"file"}) {
		t.Errorf("names = %q, want only the file", names)
	}
	info, err := os.Stat(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<td>5</td>", info.ModTime().UTC().Format("2006-01-02 15:04")} {
		if !strings.Contains(page, want) {
			t.Errorf("page = %q, want it to contain %q", page, want)
		}
	}
}

func TestSendsIndex(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "<p>home", dir, "index.html")
	writeFile(t, "hello", dir, "docs", "index.html", "file")
	resp := directory.Respond(request("GET", "/"))
	if got := content(t, resp); got != "<p>home" || resp.Header.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("GET / = %q with Content-Type %q, want index.html", got, resp.Header.Get("Content-Type"))
	}
	page := content(t, directory.Respond(request("GET", "/docs/")))
	if names, _ := links(t, "/docs/", page); !slices.Equal(names, []string{"../", "index.html/"}) {
		t.Errorf("names = %q, want a listing if index.html is a directory", names)
	}
}

func TestForbidsUnreadableIndex(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read every file")
	}
	directory, dir := share(t)
	writeFile(t, "private", dir, "index.html")
	if err := os.Chmod(filepath.Join(dir, "index.html"), 0); err != nil {
		t.Fatal(err)
	}
	if resp := directory.Respond(request("GET", "/")); resp.Status != http1.StatusForbidden {
		t.Errorf("status = %s, want 403 instead of a listing", resp.Status)
	}
}

func TestRedirectsToDirectory(t *testing.T) {
	directory, dir := share(t)
	names := []string{"docs", "a b", "ไทย", "line\r\nX-Evil: 1", "what?", "a:b"}
	for _, name := range names {
		writeFile(t, "", dir, name, "file")
		resp := directory.Respond(request("GET", "/"+name))
		if resp.Status != http1.StatusMovedPermanently {
			t.Errorf("GET %q status = %s, want 301", name, resp.Status)
			continue
		}
		location := resp.Header.Get("Location")
		if strings.ContainsAny(location, "\r\n") {
			t.Errorf("Location = %q, want no line break", location)
		}
		target, err := (&url.URL{Scheme: "http", Host: "a", Path: "/" + name}).Parse(location)
		if err != nil {
			t.Fatal(err)
		}
		if target.Host != "a" || target.Path != "/"+name+"/" {
			t.Errorf("Location = %q, want /%s/ on the same host", location, name)
		}
	}
}
