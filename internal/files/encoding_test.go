package files

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/thirathawat/file-server/internal/http1"
)

func decompress(compressed string) (string, error) {
	r, err := gzip.NewReader(strings.NewReader(compressed))
	if err != nil {
		return "", err
	}
	text, err := io.ReadAll(r)
	return string(text), err
}

func TestCompresses(t *testing.T) {
	directory, dir := share(t)
	text := strings.Repeat("hello, world\n", 10_000)
	for _, name := range []string{"a.txt", "a.html", "a.css", "a.js", "a.json", "a.xml", "a.svg", "a.wasm"} {
		writeFile(t, text, dir, name)
		resp := directory.Respond(request("GET", "/"+name, "Accept-Encoding", "gzip"))
		if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
			t.Errorf("%s Content-Encoding = %q, want gzip", name, got)
			content(t, resp)
			continue
		}
		if got := resp.Content.Length(); got != -1 {
			t.Errorf("%s length = %d, want -1, because it isn't known", name, got)
		}
		if got := resp.Header.Get("Accept-Ranges"); got != "" {
			t.Errorf("%s Accept-Ranges = %q, want none for a compressed file", name, got)
		}
		if got, err := decompress(content(t, resp)); err != nil || got != text {
			t.Errorf("%s content = %.50q (%d bytes), %v, want the file", name, got, len(got), err)
		}
	}
}

func TestDoesNotCompress(t *testing.T) {
	directory, dir := share(t)
	for _, name := range []string{"a.txt", "a.png", "a.zip", "unknown"} {
		writeFile(t, "hello", dir, name)
	}
	tests := []struct {
		name   string
		path   string
		fields []string
		varies bool
	}{
		{"image", "/a.png", []string{"Accept-Encoding", "gzip"}, false},
		{"archive", "/a.zip", []string{"Accept-Encoding", "gzip"}, false},
		{"unknown type", "/unknown", []string{"Accept-Encoding", "gzip"}, false},
		{"client without gzip", "/a.txt", nil, true},
		{"range", "/a.txt", []string{"Accept-Encoding", "gzip", "Range", "bytes=0-"}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp := directory.Respond(request("GET", test.path, test.fields...))
			if got := content(t, resp); got != "hello" {
				t.Errorf("content = %q, want hello", got)
			}
			if got := resp.Header.Get("Content-Encoding"); got != "" {
				t.Errorf("Content-Encoding = %q, want none", got)
			}
			if got := resp.Header.Get("Vary"); (got == "Accept-Encoding") != test.varies {
				t.Errorf("Vary = %q, want Accept-Encoding: %t", got, test.varies)
			}
		})
	}
}

func TestChoosesEncoding(t *testing.T) {
	tests := []struct {
		accept []string
		want   bool
	}{
		{nil, false},
		{[]string{""}, false},
		{[]string{"gzip"}, true},
		{[]string{"GZIP"}, true},
		{[]string{"x-gzip"}, true},
		{[]string{"deflate, gzip, br"}, true},
		{[]string{"br", "gzip"}, true},
		{[]string{"br"}, false},
		{[]string{"gzipped"}, false},
		{[]string{"*"}, true},
		{[]string{"*;q=0"}, false},
		{[]string{"gzip;q=0, *"}, false},
		{[]string{"*;q=0, gzip"}, true},
		{[]string{"gzip ; Q=0.5"}, true},
		{[]string{"gzip;q=0"}, false},
		{[]string{"gzip;q=0.000"}, false},
		{[]string{"gzip;q=2"}, false},
		{[]string{"gzip;q=high"}, false},
		{[]string{"gzip;level=1"}, false},
		{[]string{"gzip;q=0.5, identity"}, false},
		{[]string{"gzip, identity;q=0.5"}, true},
		{[]string{"identity, gzip"}, true},
	}
	directory, dir := share(t)
	writeFile(t, "hello", dir, "a.txt")
	for _, test := range tests {
		var fields []string
		for _, value := range test.accept {
			fields = append(fields, "Accept-Encoding", value)
		}
		resp := directory.Respond(request("GET", "/a.txt", fields...))
		content(t, resp)
		if got := resp.Header.Get("Content-Encoding") == "gzip"; got != test.want {
			t.Errorf("compressed = %t for Accept-Encoding %q, want %t", got, test.accept, test.want)
		}
	}
}

func TestCompressedFileHasOwnTag(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "a.txt")
	plain := etag(t, directory, "/a.txt")
	resp := directory.Respond(request("GET", "/a.txt", "Accept-Encoding", "gzip"))
	content(t, resp)
	compressed := resp.Header.Get("ETag")
	if compressed == plain {
		t.Errorf("ETag = %q for both encodings, want different ones", plain)
	}

	for tag, want := range map[string]http1.Status{compressed: http1.StatusNotModified, plain: http1.StatusOK} {
		resp := directory.Respond(request("GET", "/a.txt", "Accept-Encoding", "gzip", "If-None-Match", tag))
		content(t, resp)
		if resp.Status != want {
			t.Errorf("status = %s for the tag %s, want %s", resp.Status, tag, want)
		}
		if got := resp.Header.Get("Vary"); got != "Accept-Encoding" {
			t.Errorf("Vary = %q with status %s, want Accept-Encoding", got, resp.Status)
		}
	}
}

func TestContinuesOnlyUncompressedFile(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "a.txt")
	plain := etag(t, directory, "/a.txt")
	resp := directory.Respond(request("GET", "/a.txt", "Accept-Encoding", "gzip"))
	content(t, resp)
	tests := []struct {
		name    string
		known   string
		status  http1.Status
		content string
	}{
		{"uncompressed", plain, http1.StatusPartialContent, "el"},
		{"compressed", resp.Header.Get("ETag"), http1.StatusOK, "hello"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp := directory.Respond(request("GET", "/a.txt",
				"Accept-Encoding", "gzip", "Range", "bytes=1-2", "If-Range", test.known))
			got := content(t, resp)
			if resp.Status != test.status || got != test.content || resp.Header.Get("ETag") != plain {
				t.Errorf("response = %s %q with ETag %s, want %s %q with %s",
					resp.Status, got, resp.Header.Get("ETag"), test.status, test.content, plain)
			}
		})
	}
}

func TestCompressesSameTypesForHead(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "a.txt")
	resp := directory.Respond(request("HEAD", "/a.txt", "Accept-Encoding", "gzip"))
	content(t, resp)
	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q for HEAD, want gzip as for GET", got)
	}
}

func TestIsCompressible(t *testing.T) {
	for contentType, want := range map[string]bool{
		"application/ld+json":      true,
		"application/atom+xml":     true,
		"text/plain;charset=utf-8": true,
		"application/zip":          false,
		"invalid/":                 false,
	} {
		if got := isCompressible(contentType); got != want {
			t.Errorf("isCompressible(%q) = %t, want %t", contentType, got, want)
		}
	}
}

func TestReportsFileThatShrinksWhileCompressing(t *testing.T) {
	directory, dir := share(t)
	writeFile(t, "hello", dir, "a.txt")
	resp := directory.Respond(request("GET", "/a.txt", "Accept-Encoding", "gzip"))
	writeFile(t, "hell", dir, "a.txt")
	if _, err := resp.Content.WriteTo(new(bytes.Buffer)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("WriteTo() error = %v, want %v", err, io.ErrUnexpectedEOF)
	}
	if err := resp.Content.Close(); err != nil {
		t.Error(err)
	}
}
