package server

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"github.com/thirathawat/file-server/internal/http1"
)

// serveConn answers the requests from conn in order until one of them is the last, the
// client leaves or is silent for too long, or ctx is canceled. Then it closes conn.
func (s *Server) serveConn(ctx context.Context, conn net.Conn) error {
	defer conn.Close()
	defer context.AfterFunc(ctx, func() {
		time.AfterFunc(shutdownGrace, func() { conn.Close() })
	})()

	client := &timedConn{Conn: conn}
	requests := http1.NewReader(client)
	for {
		if err := client.waitForRequest(ctx, requests); err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, os.ErrDeadlineExceeded) {
				return nil
			}
			return err
		}
		isLast, err := s.answer(ctx, client, requests)
		if err != nil {
			return err
		}
		if isLast {
			client.hangUp()
			return nil
		}
	}
}

// answer reads a request and responds to it. It reports whether the connection can't
// have another request.
func (s *Server) answer(ctx context.Context, client *timedConn, requests *http1.Reader) (isLast bool, err error) {
	req, err := client.readRequest(requests)
	var invalid *http1.RequestError
	if errors.As(err, &invalid) {
		req = &http1.Request{ShouldClose: true}
		return true, http1.WriteResponse(client, req, http1.StatusResponse(invalid.Status))
	}
	if err != nil {
		return true, err
	}
	req.Body.SendContinueOnRead(client)
	resp := s.handler(req)
	if ctx.Err() != nil || !req.Body.IsRead() {
		req.ShouldClose = true
	}
	err = http1.WriteResponse(client, req, resp)
	return req.ShouldClose || ctx.Err() != nil, err
}

const (
	// clientTimeout is how long a client can take to start a request, to send its
	// head, and to make progress in a body or a response.
	clientTimeout = 60 * time.Second
	// hangUpTimeout is how long a client can take to close its side of the
	// connection after the last response.
	hangUpTimeout = 5 * time.Second
	// maxWriteSize is the number of bytes that count as progress in a response.
	maxWriteSize = 32 << 10
)

// timedConn is a connection that fails if its client is silent for too long.
type timedConn struct {
	net.Conn
	// inBody means that each read has its own timeout. Otherwise, reads share the
	// deadline that is already set.
	inBody bool
}

// waitForRequest returns when a request starts. The error is io.EOF if the client
// leaves, or os.ErrDeadlineExceeded if it's silent for too long. If ctx is canceled,
// it closes the connection and returns the error of ctx.
func (c *timedConn) waitForRequest(ctx context.Context, requests *http1.Reader) error {
	c.inBody = false
	if err := c.SetReadDeadline(time.Now().Add(clientTimeout)); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	err := requests.Wait()
	if !stop() {
		return ctx.Err()
	}
	return err
}

// readRequest reads a request up to its body.
func (c *timedConn) readRequest(requests *http1.Reader) (*http1.Request, error) {
	if err := c.SetReadDeadline(time.Now().Add(clientTimeout)); err != nil {
		return nil, err
	}
	req, err := requests.ReadRequest()
	c.inBody = true
	return req, err
}

// Read implements net.Conn.
func (c *timedConn) Read(p []byte) (int, error) {
	if c.inBody {
		if err := c.SetReadDeadline(time.Now().Add(clientTimeout)); err != nil {
			return 0, err
		}
	}
	return c.Conn.Read(p)
}

// Write implements net.Conn.
func (c *timedConn) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		if err := c.SetWriteDeadline(time.Now().Add(clientTimeout)); err != nil {
			return written, err
		}
		n, err := c.Conn.Write(p[written:min(len(p), written+maxWriteSize)])
		written += n
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// hangUp tells the client that no more responses follow, and waits until it closes
// the connection too. Closing earlier can destroy a response on its way to a client
// that is still sending.
func (c *timedConn) hangUp() {
	conn, ok := c.Conn.(interface{ CloseWrite() error })
	if !ok || conn.CloseWrite() != nil || c.SetReadDeadline(time.Now().Add(hangUpTimeout)) != nil {
		return
	}
	discarded := make([]byte, 4<<10)
	for {
		if _, err := c.Conn.Read(discarded); err != nil {
			return
		}
	}
}
