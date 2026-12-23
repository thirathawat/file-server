// Package http1 reads requests and writes responses in HTTP/1.1, as RFC 9112 defines it.
package http1

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"net/url"
	"strings"
)

// Request is a request from a client.
type Request struct {
	Method string
	// Path is the decoded path of the target. It starts with a slash, except in a
	// request about the whole server, where it's "*".
	Path   string
	Header textproto.MIMEHeader
	Body   *Body
	// ShouldClose means that the connection closes after the response.
	ShouldClose bool
	// IsHTTP10 means that the client might not understand features of HTTP/1.1.
	IsHTTP10 bool
}

// RequestError reports that a client sent an invalid or unsupported request. Nothing
// more can be read from its connection.
type RequestError struct {
	// Status describes the problem to the client.
	Status Status
	reason string
}

// Error implements error.
func (e *RequestError) Error() string {
	return e.reason
}

func badRequest(format string, args ...any) error {
	return &RequestError{Status: StatusBadRequest, reason: fmt.Sprintf(format, args...)}
}

// Reader reads the requests of one connection.
type Reader struct {
	buf *bufio.Reader
}

// NewReader returns a reader of the requests in r.
func NewReader(r io.Reader) *Reader {
	return &Reader{buf: bufio.NewReader(r)}
}

// Wait returns when a request starts. If the client closes the connection instead, the
// error is io.EOF.
func (r *Reader) Wait() error {
	_, err := r.buf.Peek(1)
	return err
}

// ReadRequest reads the next request up to its body. Read the body of the previous
// request first. The error is a *RequestError if the request is invalid.
func (r *Reader) ReadRequest() (*Request, error) {
	head := lineReader{buf: r.buf, remaining: maxHeadSize}
	line, err := head.readLine()
	if err == nil && line == "" {
		// Some clients send an extra empty line after a body.
		line, err = head.readLine()
	}
	if errors.Is(err, errTooLong) {
		return nil, &RequestError{Status: StatusURITooLong, reason: "request line is too long"}
	}
	if err != nil {
		return nil, err
	}
	req, err := parseRequestLine(line)
	if err != nil {
		return nil, err
	}
	req.Header, err = head.readFields()
	if err != nil {
		return nil, err
	}
	if err := checkHost(req); err != nil {
		return nil, err
	}
	req.ShouldClose = req.IsHTTP10 || hasCloseOption(req.Header)
	req.Body, err = newBody(req, r.buf)
	if err != nil {
		return nil, err
	}
	return req, nil
}

func parseRequestLine(line string) (*Request, error) {
	parts := strings.Split(line, " ")
	if len(parts) != 3 {
		return nil, badRequest("request line %q doesn't have three parts", line)
	}
	method, target, version := parts[0], parts[1], parts[2]
	if !isToken(method) {
		return nil, badRequest("invalid method %q", method)
	}
	isHTTP10, err := parseVersion(version)
	if err != nil {
		return nil, err
	}
	path, err := parseTarget(method, target)
	if err != nil {
		return nil, err
	}
	return &Request{Method: method, Path: path, IsHTTP10: isHTTP10}, nil
}

func parseVersion(version string) (isHTTP10 bool, err error) {
	digits, ok := strings.CutPrefix(version, "HTTP/")
	if !ok || len(digits) != 3 || !isDigit(digits[0]) || digits[1] != '.' || !isDigit(digits[2]) {
		return false, badRequest("invalid version %q", version)
	}
	if digits[0] != '1' {
		return false, &RequestError{Status: StatusHTTPVersionNotSupported, reason: "unsupported version " + version}
	}
	return digits[2] == '0', nil
}

// parseTarget returns the decoded path of a request target.
func parseTarget(method, target string) (string, error) {
	if target == "*" && method == "OPTIONS" {
		return target, nil
	}
	parsed, err := url.ParseRequestURI(target)
	if err != nil {
		return "", badRequest("invalid target %q", target)
	}
	if parsed.Host != "" && parsed.Path == "" {
		return "/", nil
	}
	if !strings.HasPrefix(parsed.Path, "/") {
		return "", badRequest("invalid target %q", target)
	}
	return parsed.Path, nil
}

func checkHost(req *Request) error {
	hosts := req.Header.Values("Host")
	if len(hosts) == 0 && req.IsHTTP10 {
		return nil
	}
	if len(hosts) != 1 {
		return badRequest("%d Host fields instead of 1", len(hosts))
	}
	parsed, err := url.Parse("//" + hosts[0])
	if err != nil || parsed.Host != hosts[0] {
		return badRequest("invalid host %q", hosts[0])
	}
	return nil
}

func hasCloseOption(header textproto.MIMEHeader) bool {
	for _, value := range header.Values("Connection") {
		for option := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.Trim(option, " \t"), "close") {
				return true
			}
		}
	}
	return false
}

// maxHeadSize is the largest size, in bytes, of a request without its body. It also
// limits each line between the chunks of a body, and the trailer.
const maxHeadSize = 32 << 10

// errTooLong means that lines exceed the size limit of a lineReader.
var errTooLong = errors.New("lines are too long")

// lineReader reads lines of a limited total size.
type lineReader struct {
	buf       *bufio.Reader
	remaining int
}

// readLine returns the next line without its line break.
func (r *lineReader) readLine() (string, error) {
	var line []byte
	for {
		part, err := r.buf.ReadSlice('\n')
		if len(part) > r.remaining {
			return "", errTooLong
		}
		r.remaining -= len(part)
		line = append(line, part...)
		if err == nil {
			break
		}
		if errors.Is(err, io.EOF) {
			return "", io.ErrUnexpectedEOF
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return "", err
		}
	}
	text, ok := strings.CutSuffix(string(line), "\r\n")
	if !ok {
		return "", badRequest("line doesn't end with CRLF")
	}
	return text, nil
}

// readFields reads header or trailer fields and the empty line after them.
func (r *lineReader) readFields() (textproto.MIMEHeader, error) {
	fields := textproto.MIMEHeader{}
	for {
		line, err := r.readLine()
		if errors.Is(err, errTooLong) {
			return nil, &RequestError{Status: StatusHeaderFieldsTooLarge, reason: "fields are too large"}
		}
		if err != nil {
			return nil, err
		}
		if line == "" {
			return fields, nil
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || !isToken(name) || strings.ContainsFunc(value, isInvalidInValue) {
			return nil, badRequest("invalid field %q", line)
		}
		fields.Add(name, strings.Trim(value, " \t"))
	}
}

// isToken reports whether s is a token, which names methods and fields.
func isToken(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(c rune) bool {
		isAlphanumeric := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		return !isAlphanumeric && !strings.ContainsRune("!#$%&'*+-.^_`|~", c)
	})
}

func isInvalidInValue(c rune) bool {
	return c < ' ' && c != '\t' || c == 0x7f
}

func isDigit(c byte) bool {
	return '0' <= c && c <= '9'
}
