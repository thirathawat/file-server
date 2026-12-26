package http1

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReadRequest(t *testing.T) {
	tests := []struct {
		name      string
		head      string
		method    string
		path      string
		closes    bool
		isHTTP10  bool
		fieldName string
		field     string
	}{
		{
			name:      "simple",
			head:      "GET / HTTP/1.1\r\nHost: a\r\n\r\n",
			method:    "GET",
			path:      "/",
			fieldName: "Host",
			field:     "a",
		},
		{
			name:   "encoded path",
			head:   "GET /my%20file%2Fa?b=%20c HTTP/1.1\r\nHost: a\r\n\r\n",
			method: "GET",
			path:   "/my file/a",
		},
		{
			name:   "path that starts with two slashes",
			head:   "GET //a/b HTTP/1.1\r\nHost: a\r\n\r\n",
			method: "GET",
			path:   "//a/b",
		},
		{
			name:   "absolute target",
			head:   "GET http://a:80/b HTTP/1.1\r\nHost: a:80\r\n\r\n",
			method: "GET",
			path:   "/b",
		},
		{
			name:   "absolute target without path",
			head:   "GET http://a HTTP/1.1\r\nHost: a\r\n\r\n",
			method: "GET",
			path:   "/",
		},
		{
			name:   "whole server",
			head:   "OPTIONS * HTTP/1.1\r\nHost: a\r\n\r\n",
			method: "OPTIONS",
			path:   "*",
		},
		{
			name:      "field name in another case and spaces around value",
			head:      "GET / HTTP/1.1\r\nhOST: a\r\naccept-ENCODING: \t gzip \t\r\n\r\n",
			method:    "GET",
			path:      "/",
			fieldName: "Accept-Encoding",
			field:     "gzip",
		},
		{
			name:   "empty line before request",
			head:   "\r\nGET / HTTP/1.1\r\nHost: a\r\n\r\n",
			method: "GET",
			path:   "/",
		},
		{
			name:   "empty host",
			head:   "GET / HTTP/1.1\r\nHost:\r\n\r\n",
			method: "GET",
			path:   "/",
		},
		{
			name:      "IPv6 host",
			head:      "GET / HTTP/1.1\r\nHost: [::1]:8080\r\n\r\n",
			method:    "GET",
			path:      "/",
			fieldName: "Host",
			field:     "[::1]:8080",
		},
		{
			name:   "close option",
			head:   "GET / HTTP/1.1\r\nHost: a\r\nConnection: x\r\nConnection: y , Close\r\n\r\n",
			method: "GET",
			path:   "/",
			closes: true,
		},
		{
			name:     "HTTP/1.0 without host",
			head:     "GET / HTTP/1.0\r\n\r\n",
			method:   "GET",
			path:     "/",
			closes:   true,
			isHTTP10: true,
		},
		{
			name:   "later minor version",
			head:   "GET / HTTP/1.2\r\nHost: a\r\n\r\n",
			method: "GET",
			path:   "/",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// One byte at a time shows that the result doesn't depend on how the network splits the request.
			req, err := NewReader(iotest.OneByteReader(strings.NewReader(test.head))).ReadRequest()
			if err != nil {
				t.Fatalf("ReadRequest() error = %v", err)
			}
			if req.Method != test.method || req.Path != test.path {
				t.Errorf("ReadRequest() = %s %q, want %s %q", req.Method, req.Path, test.method, test.path)
			}
			if req.ShouldClose != test.closes {
				t.Errorf("ShouldClose = %t, want %t", req.ShouldClose, test.closes)
			}
			if req.IsHTTP10 != test.isHTTP10 {
				t.Errorf("IsHTTP10 = %t, want %t", req.IsHTTP10, test.isHTTP10)
			}
			if got := req.Header.Get(test.fieldName); got != test.field {
				t.Errorf("field %s = %q, want %q", test.fieldName, got, test.field)
			}
			if !req.Body.IsRead() {
				t.Error("IsRead() = false for a request without a body, want true")
			}
		})
	}
}

func TestReadRequestRejectsInvalid(t *testing.T) {
	const valid = "GET / HTTP/1.1\r\nHost: a\r\n"
	tests := []struct {
		name string
		head string
		want Status
	}{
		{"two parts", "GET /\r\n\r\n", StatusBadRequest},
		{"four parts", "GET / a HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"two spaces", "GET  / HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"no method", " / HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"invalid method", "G(T / HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"relative path", "GET a HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"whole server for GET", "GET * HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"invalid escape", "GET /%zz HTTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"not HTTP", "GET / FTP/1.1\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"long version", "GET / HTTP/1.10\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"minor version that isn't a digit", "GET / HTTP/1.x\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"HTTP/2", "GET / HTTP/2.0\r\nHost: a\r\n\r\n", StatusHTTPVersionNotSupported},
		{"two empty lines before request", "\r\n\r\n" + valid + "\r\n", StatusBadRequest},
		{"line that ends without CR", "GET / HTTP/1.1\nHost: a\r\n\r\n", StatusBadRequest},
		{"no colon", valid + "Accept\r\n\r\n", StatusBadRequest},
		{"no field name", valid + ": b\r\n\r\n", StatusBadRequest},
		{"space before colon", valid + "Accept : b\r\n\r\n", StatusBadRequest},
		{"folded line", valid + "Accept: b\r\n c\r\n\r\n", StatusBadRequest},
		{"DEL in value", valid + "Accept: b\x7f\r\n\r\n", StatusBadRequest},
		{"control character in value", valid + "Accept: b\x00\r\n\r\n", StatusBadRequest},
		{"CR in value", valid + "Accept: b\rc\r\n\r\n", StatusBadRequest},
		{"no host", "GET / HTTP/1.1\r\n\r\n", StatusBadRequest},
		{"two hosts", valid + "Host: a\r\n\r\n", StatusBadRequest},
		{"two hosts in HTTP/1.0", "GET / HTTP/1.0\r\nHost: a\r\nHost: a\r\n\r\n", StatusBadRequest},
		{"invalid host", "GET / HTTP/1.1\r\nHost: a/b\r\n\r\n", StatusBadRequest},
		{"negative length", valid + "Content-Length: -1\r\n\r\n", StatusBadRequest},
		{"signed length", valid + "Content-Length: +1\r\n\r\n", StatusBadRequest},
		{"empty length", valid + "Content-Length:\r\n\r\n", StatusBadRequest},
		{"huge length", valid + "Content-Length: 9223372036854775808\r\n\r\n", StatusBadRequest},
		{"two lengths", valid + "Content-Length: 1\r\nContent-Length: 1\r\n\r\n", StatusBadRequest},
		{"length and encoding", valid + "Content-Length: 1\r\nTransfer-Encoding: chunked\r\n\r\n", StatusBadRequest},
		{"encoding in HTTP/1.0", "PUT / HTTP/1.0\r\nTransfer-Encoding: chunked\r\n\r\n", StatusBadRequest},
		{"last encoding isn't chunked", valid + "Transfer-Encoding: chunked, gzip\r\n\r\n", StatusBadRequest},
		{"empty encoding", valid + "Transfer-Encoding:\r\n\r\n", StatusBadRequest},
		{"unknown encoding", valid + "Transfer-Encoding: gzip, chunked\r\n\r\n", StatusNotImplemented},
		{"two encodings", valid + "Transfer-Encoding: chunked\r\nTransfer-Encoding: chunked\r\n\r\n", StatusNotImplemented},
		{"long target", "GET /" + strings.Repeat("a", maxHeadSize) + " HTTP/1.1\r\nHost: a\r\n\r\n", StatusURITooLong},
		{"long field", valid + "Accept: " + strings.Repeat("a", maxHeadSize) + "\r\n\r\n", StatusHeaderFieldsTooLarge},
		{"many fields", valid + strings.Repeat("Accept: a\r\n", maxHeadSize/11) + "\r\n", StatusHeaderFieldsTooLarge},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewReader(strings.NewReader(test.head)).ReadRequest()
			var invalid *RequestError
			if !errors.As(err, &invalid) {
				t.Fatalf("ReadRequest() error = %v, want a RequestError", err)
			}
			if invalid.Status != test.want {
				t.Errorf("ReadRequest() status = %d (%v), want %d", invalid.Status, err, test.want)
			}
		})
	}
}

func TestReadRequestAcceptsLongestHead(t *testing.T) {
	const start, end = "GET / HTTP/1.1\r\nHost: a\r\nAccept: ", "\r\n\r\n"
	head := start + strings.Repeat("a", maxHeadSize-len(start)-len(end)) + end
	if _, err := NewReader(strings.NewReader(head)).ReadRequest(); err != nil {
		t.Errorf("ReadRequest() error = %v for a head of %d bytes", err, len(head))
	}
}

func TestReadRequestReportsLostConnection(t *testing.T) {
	const request = "GET / HTTP/1.1\r\nHost: a\r\n\r\n"
	for size := range len(request) {
		_, err := NewReader(strings.NewReader(request[:size])).ReadRequest()
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("ReadRequest() of %q error = %v, want %v", request[:size], err, io.ErrUnexpectedEOF)
		}
	}

	lost := errors.New("lost")
	_, err := NewReader(iotest.ErrReader(lost)).ReadRequest()
	if !errors.Is(err, lost) {
		t.Errorf("ReadRequest() error = %v, want %v", err, lost)
	}
}

func TestWait(t *testing.T) {
	r := NewReader(strings.NewReader("GET / HTTP/1.1\r\nHost: a\r\n\r\n"))
	if err := r.Wait(); err != nil {
		t.Fatalf("Wait() error = %v before a request", err)
	}
	if _, err := r.ReadRequest(); err != nil {
		t.Fatalf("ReadRequest() error = %v after Wait", err)
	}
	if err := r.Wait(); !errors.Is(err, io.EOF) {
		t.Errorf("Wait() error = %v at the end, want %v", err, io.EOF)
	}
}

func TestBody(t *testing.T) {
	tests := []struct {
		name string
		rest string
		want string
	}{
		{"length", "Content-Length: 5\r\n\r\nhello", "hello"},
		{"no length", "\r\n", ""},
		{"zero length", "Content-Length: 0\r\n\r\n", ""},
		{"chunks", "Transfer-Encoding: Chunked\r\n\r\n3\r\nhel\r\n2\r\nlo\r\n0\r\n\r\n", "hello"},
		{"no chunks", "Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n", ""},
		{"chunk size in upper case", "Transfer-Encoding: chunked\r\n\r\n0A\r\n0123456789\r\n0\r\n\r\n", "0123456789"},
		{"chunk extension and trailer", "Transfer-Encoding: chunked\r\n\r\n5 ;a=b\r\nhello\r\n0;c\r\nExpires: never\r\n\r\n", "hello"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			const next = "GET /next HTTP/1.1\r\nHost: a\r\n\r\n"
			r := NewReader(iotest.OneByteReader(strings.NewReader("PUT / HTTP/1.1\r\nHost: a\r\n" + test.rest + next)))
			req, err := r.ReadRequest()
			if err != nil {
				t.Fatalf("ReadRequest() error = %v", err)
			}
			got, err := io.ReadAll(req.Body)
			if err != nil || string(got) != test.want {
				t.Errorf("body = %q, %v, want %q", got, err, test.want)
			}
			if !req.Body.IsRead() {
				t.Error("IsRead() = false after the end, want true")
			}
			// A body that ends in the wrong place breaks the next request.
			after, err := r.ReadRequest()
			if err != nil {
				t.Fatalf("ReadRequest() error = %v after the body", err)
			}
			if after.Path != "/next" {
				t.Errorf("next path = %q, want /next", after.Path)
			}
		})
	}
}

func TestBodyOfZeroLengthIsRead(t *testing.T) {
	req, err := NewReader(strings.NewReader("PUT / HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\n\r\n")).ReadRequest()
	if err != nil {
		t.Fatalf("ReadRequest() error = %v", err)
	}
	if !req.Body.IsRead() {
		t.Error("IsRead() = false before a read, want true")
	}
}

// eagerReader returns io.EOF together with the last bytes.
type eagerReader struct {
	*strings.Reader
}

func (r eagerReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if r.Len() == 0 {
		err = io.EOF
	}
	return n, err
}

func TestBodyEndsWithSource(t *testing.T) {
	want := strings.Repeat("a", 10_000)
	input := "PUT / HTTP/1.1\r\nHost: a\r\nContent-Length: 10000\r\n\r\n" + want
	req, err := NewReader(eagerReader{strings.NewReader(input)}).ReadRequest()
	if err != nil {
		t.Fatalf("ReadRequest() error = %v", err)
	}
	got := make([]byte, 2*len(want))
	n, err := io.ReadFull(req.Body, got)
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(got[:n]) != want || !req.Body.IsRead() {
		t.Errorf("read %d bytes, %v, IsRead() = %t, want the whole body", n, err, req.Body.IsRead())
	}
}

func TestBodyRejectsInvalid(t *testing.T) {
	const chunked = "Transfer-Encoding: chunked\r\n\r\n"
	tests := []struct {
		name string
		rest string
		want Status // 0 if the connection was lost.
	}{
		{"short body", "Content-Length: 5\r\n\r\nhell", 0},
		{"short chunk", chunked + "5\r\nhell", 0},
		{"no end of chunk", chunked + "5\r\nhello", 0},
		{"no last chunk", chunked + "5\r\nhello\r\n", 0},
		{"no end of trailer", chunked + "0\r\n", 0},
		{"no chunk size", chunked + "\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"signed chunk size", chunked + "+5\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"prefixed chunk size", chunked + "0x5\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"huge chunk size", chunked + "8000000000000000\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"chunk longer than its size", chunked + "4\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"no line break after chunk", chunked + "5\r\nhelloXX0\r\n\r\n", StatusBadRequest},
		{"chunk line that ends without CR", chunked + "5\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"CR in extension", chunked + "5;a\rb\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"long extension", chunked + "5;" + strings.Repeat("a", maxHeadSize) + "\r\nhello\r\n0\r\n\r\n", StatusBadRequest},
		{"long trailer", chunked + "0\r\n" + strings.Repeat("a: b\r\n", maxHeadSize) + "\r\n", StatusHeaderFieldsTooLarge},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req, err := NewReader(strings.NewReader("PUT / HTTP/1.1\r\nHost: a\r\n" + test.rest)).ReadRequest()
			if err != nil {
				t.Fatalf("ReadRequest() error = %v", err)
			}
			_, err = io.Copy(io.Discard, req.Body)
			var invalid *RequestError
			switch {
			case test.want == 0:
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("Read() error = %v, want %v", err, io.ErrUnexpectedEOF)
				}
			case !errors.As(err, &invalid):
				t.Errorf("Read() error = %v, want a RequestError", err)
			case invalid.Status != test.want:
				t.Errorf("Read() status = %d (%v), want %d", invalid.Status, err, test.want)
			}
			if req.Body.IsRead() {
				t.Error("IsRead() = true for a broken body, want false")
			}
			if _, again := req.Body.Read(make([]byte, 1)); !errors.Is(again, err) {
				t.Errorf("second Read() error = %v, want %v", again, err)
			}
		})
	}
}

func TestBodyAsksClientToContinue(t *testing.T) {
	const asks = "HTTP/1.1 100 Continue\r\n\r\n"
	tests := []struct {
		name string
		head string
		want string
	}{
		{"client waits", "PUT / HTTP/1.1\r\nHost: a\r\nExpect: 100-Continue\r\nContent-Length: 5\r\n\r\nhello", asks},
		{"client waits with chunks", "PUT / HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", asks},
		{"client doesn't wait", "PUT / HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nhello", ""},
		{"no body", "PUT / HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\n\r\n", ""},
		{"HTTP/1.0", "PUT / HTTP/1.0\r\nExpect: 100-continue\r\nContent-Length: 5\r\n\r\nhello", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req, err := NewReader(strings.NewReader(test.head)).ReadRequest()
			if err != nil {
				t.Fatalf("ReadRequest() error = %v", err)
			}
			var sent strings.Builder
			req.Body.SendContinueOnRead(&sent)
			if sent.Len() > 0 {
				t.Errorf("sent %q before a read, want nothing", sent.String())
			}
			if _, err := io.ReadAll(iotest.OneByteReader(req.Body)); err != nil {
				t.Errorf("Read() error = %v", err)
			}
			if sent.String() != test.want {
				t.Errorf("sent %q, want %q", sent.String(), test.want)
			}
		})
	}
}

func TestBodyReportsLostConnectionBeforeContinue(t *testing.T) {
	req, err := NewReader(strings.NewReader("PUT / HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\nContent-Length: 5\r\n\r\nhello")).ReadRequest()
	if err != nil {
		t.Fatalf("ReadRequest() error = %v", err)
	}
	lost := errors.New("lost")
	req.Body.SendContinueOnRead(&brokenWriter{err: lost})
	for range 2 {
		if n, err := req.Body.Read(make([]byte, 5)); n != 0 || !errors.Is(err, lost) {
			t.Errorf("Read() = %d, %v, want %v", n, err, lost)
		}
	}
}

func FuzzReadRequest(f *testing.F) {
	f.Add("GET / HTTP/1.1\r\nHost: a\r\n\r\n")
	f.Add("PUT /a%20b HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nhello")
	f.Add("PUT /a HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\n5;a\r\nhello\r\n0\r\nb: c\r\n\r\n")
	f.Fuzz(func(t *testing.T, input string) {
		req, err := NewReader(strings.NewReader(input)).ReadRequest()
		if err != nil {
			return
		}
		if !strings.HasPrefix(req.Path, "/") && req.Path != "*" {
			t.Errorf("Path = %q, want a path that starts with a slash", req.Path)
		}
		size, err := io.Copy(io.Discard, req.Body)
		if size > int64(len(input)) {
			t.Errorf("body has %d bytes, more than the %d of the input", size, len(input))
		}
		if req.Body.IsRead() != (err == nil) {
			t.Errorf("IsRead() = %t after error %v", req.Body.IsRead(), err)
		}
	})
}
