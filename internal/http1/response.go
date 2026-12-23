package http1

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/textproto"
	"slices"
	"strconv"
	"time"
)

// Response is a response to a client.
type Response struct {
	Status Status
	// Header can be nil. WriteResponse adds the fields that depend on the connection
	// and the length of the content.
	Header textproto.MIMEHeader
	// Content is nil if there is none.
	Content Content
}

// Content is the content of a response.
type Content interface {
	// Length returns the number of bytes that WriteTo writes, or -1 if it isn't known.
	Length() int64
	io.WriterTo
	io.Closer
}

// Text is content in memory.
type Text string

// Length implements Content.
func (t Text) Length() int64 {
	return int64(len(t))
}

// WriteTo implements Content.
func (t Text) WriteTo(w io.Writer) (int64, error) {
	n, err := io.WriteString(w, string(t))
	return int64(n), err
}

// Close implements Content.
func (Text) Close() error {
	return nil
}

// StatusResponse returns a response that only explains its status.
func StatusResponse(status Status) *Response {
	return &Response{
		Status:  status,
		Header:  textproto.MIMEHeader{"Content-Type": {"text/plain; charset=utf-8"}},
		Content: Text(status.String() + "\n"),
	}
}

// TimeFormat is the layout of times in fields. The times must be in UTC.
const TimeFormat = "Mon, 02 Jan 2006 15:04:05 GMT"

// ParseTime parses a time in a field. Clients can use two older layouts too.
func ParseTime(text string) (time.Time, error) {
	var err error
	for _, layout := range []string{TimeFormat, time.RFC850, time.ANSIC} {
		var parsed time.Time
		parsed, err = time.Parse(layout, text)
		if err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, err
}

// writeBufferSize is large enough to send files in few system calls.
const writeBufferSize = 32 << 10

// WriteResponse writes the response to req, and closes its content. After an error,
// the client can't tell where the response ends, so close the connection.
func WriteResponse(w io.Writer, req *Request, resp *Response) (err error) {
	content := resp.Content
	if content == nil {
		content = Text("")
	}
	defer func() { err = errors.Join(err, content.Close()) }()

	length := content.Length()
	allowsContent := resp.Status.allowsContent()
	// Without a length or chunks, the content ends when the connection closes.
	isChunked := allowsContent && length < 0 && !req.IsHTTP10
	head := fmt.Appendf(nil, "HTTP/1.1 %s\r\n", resp.Status)
	head = appendField(head, "Date", time.Now().UTC().Format(TimeFormat))
	for _, name := range slices.Sorted(maps.Keys(resp.Header)) {
		for _, value := range resp.Header[name] {
			head = appendField(head, name, value)
		}
	}
	if isChunked {
		head = appendField(head, "Transfer-Encoding", "chunked")
	} else if allowsContent && length >= 0 {
		head = appendField(head, "Content-Length", strconv.FormatInt(length, 10))
	}
	if req.ShouldClose {
		head = appendField(head, "Connection", "close")
	}
	head = append(head, "\r\n"...)

	out := bufio.NewWriterSize(w, writeBufferSize)
	if _, err := out.Write(head); err != nil {
		return err
	}
	switch {
	case req.Method == "HEAD" || !allowsContent:
	case isChunked:
		err = writeChunks(out, content)
	default:
		err = writeUnchunked(out, content, length)
	}
	if err != nil {
		return err
	}
	return out.Flush()
}

func appendField(head []byte, name, value string) []byte {
	return fmt.Appendf(head, "%s: %s\r\n", name, value)
}

func writeChunks(w io.Writer, content Content) error {
	// The buffer keeps small writes from becoming a chunk each.
	chunks := bufio.NewWriterSize(chunkWriter{w}, writeBufferSize)
	if _, err := content.WriteTo(chunks); err != nil {
		return err
	}
	if err := chunks.Flush(); err != nil {
		return err
	}
	_, err := io.WriteString(w, "0\r\n\r\n")
	return err
}

// errLength means that content doesn't have the length that the client expects.
var errLength = errors.New("wrong content length")

// writeUnchunked writes content, which must have length bytes unless length is
// negative.
func writeUnchunked(w io.Writer, content Content, length int64) error {
	n, err := content.WriteTo(w)
	if err != nil {
		return err
	}
	if length >= 0 && n != length {
		return fmt.Errorf("%w: %d bytes instead of %d", errLength, n, length)
	}
	return nil
}

// chunkWriter writes each slice as one chunk. Don't write an empty slice, because an
// empty chunk ends the content. A bufio.Writer never does.
type chunkWriter struct {
	w io.Writer
}

// Write implements io.Writer.
func (c chunkWriter) Write(p []byte) (int, error) {
	if _, err := fmt.Fprintf(c.w, "%x\r\n", len(p)); err != nil {
		return 0, err
	}
	n, err := c.w.Write(p)
	if err != nil {
		return n, err
	}
	_, err = io.WriteString(c.w, "\r\n")
	return n, err
}
