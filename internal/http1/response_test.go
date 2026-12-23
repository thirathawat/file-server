package http1

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeContent writes text, and then fails with err unless it's nil.
type fakeContent struct {
	text   string
	length int64
	err    error
	// closeErr is the result of Close.
	closeErr error
	closed   bool
}

func (c *fakeContent) Length() int64 { return c.length }

func (c *fakeContent) WriteTo(w io.Writer) (int64, error) {
	n, err := io.WriteString(w, c.text)
	return int64(n), errors.Join(err, c.err)
}

func (c *fakeContent) Close() error {
	c.closed = true
	return c.closeErr
}

// parseResponse reads the response to a request with method, and its body.
func parseResponse(buf *bufio.Reader, method string) (*http.Response, string, error) {
	resp, err := http.ReadResponse(buf, &http.Request{Method: method})
	if err != nil {
		return nil, "", err
	}
	body, err := io.ReadAll(resp.Body)
	return resp, string(body), errors.Join(err, resp.Body.Close())
}

func TestWriteResponse(t *testing.T) {
	long := strings.Repeat("0123456789", 10_000)
	tests := []struct {
		name     string
		req      Request
		status   Status
		content  Content
		want     string
		length   int64 // -1 if the response doesn't declare one.
		encoding []string
		closes   bool
	}{
		{name: "text", status: StatusOK, content: Text("hello"), want: "hello", length: 5},
		{name: "no content", status: StatusOK, length: 0},
		{name: "empty content", status: StatusOK, content: Text(""), length: 0},
		{name: "HEAD", req: Request{Method: "HEAD"}, status: StatusOK, content: Text("hello"), length: 5},
		{name: "last response", req: Request{ShouldClose: true}, status: StatusOK, content: Text("hello"), want: "hello", length: 5, closes: true},
		{name: "unknown length", status: StatusOK, content: &fakeContent{text: long, length: -1}, want: long, length: -1, encoding: []string{"chunked"}},
		{name: "unknown length and nothing written", status: StatusOK, content: &fakeContent{length: -1}, length: -1, encoding: []string{"chunked"}},
		{name: "unknown length for HEAD", req: Request{Method: "HEAD"}, status: StatusOK, content: &fakeContent{text: long, length: -1}, length: -1, encoding: []string{"chunked"}},
		{name: "unknown length in HTTP/1.0", req: Request{IsHTTP10: true, ShouldClose: true}, status: StatusOK, content: &fakeContent{text: long, length: -1}, want: long, length: -1, closes: true},
		{name: "status without content", status: StatusNoContent, length: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			header := textproto.MIMEHeader{"X-Test": {"a", "b"}}
			resp := &Response{Status: test.status, Header: header, Content: test.content}
			if err := WriteResponse(&output, &test.req, resp); err != nil {
				t.Fatalf("WriteResponse() error = %v", err)
			}

			buf := bufio.NewReader(&output)
			got, body, err := parseResponse(buf, test.req.Method)
			if err != nil {
				t.Fatalf("parse response: %v", err)
			}
			if got.StatusCode != int(test.status) || got.Status != test.status.String() {
				t.Errorf("status = %q, want %q", got.Status, test.status)
			}
			if body != test.want {
				t.Errorf("body = %.50q (%d bytes), want %.50q (%d bytes)", body, len(body), test.want, len(test.want))
			}
			if got.ContentLength != test.length {
				t.Errorf("length = %d, want %d", got.ContentLength, test.length)
			}
			if !slices.Equal(got.TransferEncoding, test.encoding) {
				t.Errorf("transfer encoding = %q, want %q", got.TransferEncoding, test.encoding)
			}
			if got.Close != test.closes {
				t.Errorf("Close = %t, want %t", got.Close, test.closes)
			}
			if values := got.Header.Values("X-Test"); !slices.Equal(values, []string{"a", "b"}) {
				t.Errorf("X-Test = %q, want [a b]", values)
			}
			date, err := http.ParseTime(got.Header.Get("Date"))
			if err != nil || time.Since(date).Abs() > time.Minute {
				t.Errorf("Date = %q (%v), want the current time", got.Header.Get("Date"), err)
			}
			if rest, err := io.ReadAll(buf); err != nil || len(rest) > 0 {
				t.Errorf("%q (%v) follows the response, want nothing", rest, err)
			}
			if content, ok := test.content.(*fakeContent); ok && !content.closed {
				t.Error("content is still open")
			}
		})
	}
}

func TestWriteResponseLeavesOutContent(t *testing.T) {
	for _, status := range []Status{StatusNoContent, StatusNotModified} {
		for _, content := range []*fakeContent{nil, {text: "hello", length: 5}, {text: "hello", length: -1}} {
			t.Run(fmt.Sprintf("%s with %+v", status, content), func(t *testing.T) {
				resp := &Response{Status: status}
				if content != nil {
					resp.Content = content
				}
				var output bytes.Buffer
				if err := WriteResponse(&output, &Request{}, resp); err != nil {
					t.Fatalf("WriteResponse() error = %v", err)
				}
				head, body, _ := strings.Cut(output.String(), "\r\n\r\n")
				if strings.Contains(head, "Content-Length") || strings.Contains(head, "Transfer-Encoding") {
					t.Errorf("head = %q, want no length and no encoding", head)
				}
				if body != "" {
					t.Errorf("body = %q, want none", body)
				}
				if content != nil && !content.closed {
					t.Error("content is still open")
				}
			})
		}
	}
}

func TestWriteResponseReportsBrokenContent(t *testing.T) {
	broken := errors.New("broken")
	tests := []struct {
		name    string
		content *fakeContent
		want    error
	}{
		{"error with known length", &fakeContent{text: "hello", length: 5, err: broken}, broken},
		{"error with unknown length", &fakeContent{text: "hello", length: -1, err: broken}, broken},
		{"error when it closes", &fakeContent{text: "hello", length: 5, closeErr: broken}, broken},
		{"shorter than its length", &fakeContent{text: "hell", length: 5}, errLength},
		{"longer than its length", &fakeContent{text: "hello!", length: 5}, errLength},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			err := WriteResponse(&output, &Request{}, &Response{Status: StatusOK, Content: test.content})
			if !errors.Is(err, test.want) {
				t.Errorf("WriteResponse() error = %v, want %v", err, test.want)
			}
			if !test.content.closed {
				t.Error("content is still open")
			}
			if strings.HasSuffix(output.String(), "0\r\n\r\n") {
				t.Errorf("output = %q, looks complete to the client", output.String())
			}
		})
	}
}

// brokenWriter fails after it accepts some bytes.
type brokenWriter struct {
	remaining int
	err       error
}

func (w *brokenWriter) Write(p []byte) (int, error) {
	n := min(len(p), w.remaining)
	w.remaining -= n
	if n < len(p) {
		return n, w.err
	}
	return n, nil
}

func TestWriteResponseReportsLostConnection(t *testing.T) {
	lost := errors.New("lost")
	text := strings.Repeat("a", 3*writeBufferSize)
	for _, length := range []int64{int64(len(text)), -1} {
		for _, accepted := range []int{0, 10, writeBufferSize, len(text)} {
			resp := &Response{Status: StatusOK, Content: &fakeContent{text: text, length: length}}
			err := WriteResponse(&brokenWriter{remaining: accepted, err: lost}, &Request{}, resp)
			if !errors.Is(err, lost) {
				t.Errorf("WriteResponse() error = %v with length %d after %d bytes, want %v", err, length, accepted, lost)
			}
		}
	}
	if err := WriteResponse(&brokenWriter{err: lost}, &Request{}, StatusResponse(StatusNotFound)); !errors.Is(err, lost) {
		t.Errorf("WriteResponse() error = %v for a short response, want %v", err, lost)
	}
}

func TestStatusMatchesStandard(t *testing.T) {
	// net/http keeps older names for these.
	renamed := map[int]string{
		int(StatusURITooLong):          "URI Too Long",
		int(StatusRangeNotSatisfiable): "Range Not Satisfiable",
	}
	for status, reason := range reasons {
		want, ok := renamed[int(status)]
		if !ok {
			want = http.StatusText(int(status))
		}
		if reason != want {
			t.Errorf("reason of %d = %q, want %q", int(status), reason, want)
		}
	}
}

func TestStatusResponse(t *testing.T) {
	var output bytes.Buffer
	if err := WriteResponse(&output, &Request{}, StatusResponse(StatusNotFound)); err != nil {
		t.Fatalf("WriteResponse() error = %v", err)
	}
	got, body, err := parseResponse(bufio.NewReader(&output), "GET")
	if err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if got.Status != "404 Not Found" || body != "404 Not Found\n" {
		t.Errorf("StatusResponse(404) = %q with body %q, want 404 Not Found in both", got.Status, body)
	}
	if contentType := got.Header.Get("Content-Type"); contentType != "text/plain; charset=utf-8" {
		t.Errorf("Content-Type = %q, want plain text", contentType)
	}
}

func TestParseTime(t *testing.T) {
	want := time.Date(1994, time.November, 6, 8, 49, 37, 0, time.UTC)
	for _, text := range []string{
		"Sun, 06 Nov 1994 08:49:37 GMT",
		"Sunday, 06-Nov-94 08:49:37 GMT",
		"Sun Nov  6 08:49:37 1994",
	} {
		if got, err := ParseTime(text); err != nil || !got.Equal(want) {
			t.Errorf("ParseTime(%q) = %v, %v, want %v", text, got, err, want)
		}
	}
	if got, err := ParseTime("yesterday"); err == nil {
		t.Errorf("ParseTime(yesterday) = %v, want an error", got)
	}
}
