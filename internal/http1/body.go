package http1

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"
)

// Body reads the body of a request. Its errors are io.EOF at the end, a *RequestError
// if the body is invalid, or an error of the connection.
type Body struct {
	source io.Reader
	// expectsContinue means that the client waits before it sends the body.
	expectsContinue bool
	// continueTo gets the response that ends this wait, if it isn't nil.
	continueTo io.Writer
	// err is the error that ended the body.
	err error
}

// newBody returns the body of req, which starts at the next byte of buf.
func newBody(req *Request, buf *bufio.Reader) (*Body, error) {
	encodings, lengths := req.Header.Values("Transfer-Encoding"), req.Header.Values("Content-Length")
	expectsContinue := !req.IsHTTP10 && strings.EqualFold(req.Header.Get("Expect"), "100-continue")
	if len(encodings) > 0 {
		// Other servers might disagree about where such a body ends, which lets a
		// client hide a request in it.
		if req.IsHTTP10 || len(lengths) > 0 {
			return nil, badRequest("ambiguous body length")
		}
		names := strings.Split(strings.Join(encodings, ","), ",")
		if last := names[len(names)-1]; !strings.EqualFold(strings.Trim(last, " \t"), "chunked") {
			return nil, badRequest("last transfer encoding %q isn't chunked", last)
		}
		if len(names) > 1 {
			return nil, &RequestError{Status: StatusNotImplemented, reason: "unsupported transfer encoding"}
		}
		return &Body{source: &chunkReader{buf: buf}, expectsContinue: expectsContinue}, nil
	}
	if len(lengths) == 0 {
		return &Body{err: io.EOF}, nil
	}
	length, err := parseSize(lengths[0], 10)
	if err != nil || len(lengths) > 1 {
		return nil, badRequest("invalid Content-Length %q", lengths)
	}
	if length == 0 {
		return &Body{err: io.EOF}, nil
	}
	return &Body{source: &fixedReader{buf: buf, remaining: length}, expectsContinue: expectsContinue}, nil
}

// Read implements io.Reader.
func (b *Body) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.continueTo != nil {
		_, b.err = io.WriteString(b.continueTo, "HTTP/1.1 100 Continue\r\n\r\n")
		b.continueTo = nil
		if b.err != nil {
			return 0, b.err
		}
	}
	n, err := b.source.Read(p)
	b.err = err
	return n, err
}

// SendContinueOnRead makes the first read ask the client for the body, if the client
// waits for that. The response goes to w.
func (b *Body) SendContinueOnRead(w io.Writer) {
	if b.expectsContinue {
		b.continueTo = w
	}
}

// Err returns the error that ended the body early, or nil.
func (b *Body) Err() error {
	if b.IsRead() {
		return nil
	}
	return b.err
}

// IsRead reports whether the whole body was read, so that the next request follows.
func (b *Body) IsRead() bool {
	return errors.Is(b.err, io.EOF)
}

// fixedReader reads a body, or a part of one, whose size is known.
type fixedReader struct {
	buf       *bufio.Reader
	remaining int64
}

// Read implements io.Reader. It returns io.EOF together with the last bytes.
func (r *fixedReader) Read(p []byte) (int, error) {
	n, err := r.buf.Read(p[:min(int64(len(p)), r.remaining)])
	r.remaining -= int64(n)
	if r.remaining == 0 {
		return n, io.EOF
	}
	if errors.Is(err, io.EOF) {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

// chunkReader reads a body in the chunked encoding.
type chunkReader struct {
	buf *bufio.Reader
	// chunk is nil between chunks.
	chunk *fixedReader
}

// Read implements io.Reader.
func (r *chunkReader) Read(p []byte) (int, error) {
	if r.chunk == nil {
		size, err := r.readSize()
		if err != nil {
			return 0, err
		}
		if size == 0 {
			return 0, r.readTrailer()
		}
		r.chunk = &fixedReader{buf: r.buf, remaining: size}
	}
	n, err := r.chunk.Read(p)
	if !errors.Is(err, io.EOF) {
		return n, err
	}
	r.chunk = nil
	return n, r.readChunkEnd()
}

// readSize reads the line before a chunk. The last chunk has the size 0.
func (r *chunkReader) readSize() (int64, error) {
	lines := lineReader{buf: r.buf, remaining: maxHeadSize}
	line, err := lines.readLine()
	if errors.Is(err, errTooLong) {
		return 0, badRequest("chunk extension is too long")
	}
	if err != nil {
		return 0, err
	}
	digits, extension, _ := strings.Cut(line, ";")
	if strings.ContainsFunc(extension, isInvalidInValue) {
		return 0, badRequest("invalid chunk extension %q", extension)
	}
	size, err := parseSize(strings.TrimRight(digits, " \t"), 16)
	if err != nil {
		return 0, badRequest("invalid chunk size %q", digits)
	}
	return size, nil
}

func (r *chunkReader) readChunkEnd() error {
	var end [2]byte
	if _, err := io.ReadFull(r.buf, end[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	if string(end[:]) != "\r\n" {
		return badRequest("chunk is longer than its size")
	}
	return nil
}

// readTrailer drops the fields after the last chunk. It returns io.EOF at their end.
func (r *chunkReader) readTrailer() error {
	lines := lineReader{buf: r.buf, remaining: maxHeadSize}
	if _, err := lines.readFields(); err != nil {
		return err
	}
	return io.EOF
}

// parseSize parses digits in a base. Unlike strconv.ParseInt, it doesn't accept signs.
func parseSize(digits string, base int) (int64, error) {
	size, err := strconv.ParseUint(digits, base, 63)
	return int64(size), err
}
