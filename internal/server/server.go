// Package server accepts HTTP clients, and limits how much of the system they use.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/thirathawat/file-server/internal/http1"
)

// Handler returns the response to a request. It can read the body of the request until
// it returns.
type Handler func(*http1.Request) *http1.Response

// Server answers the requests of HTTP clients with a handler.
type Server struct {
	handler    Handler
	maxClients int
	logger     *slog.Logger
}

// New returns a server that answers at most maxClients clients at the same time. It
// logs connection problems to logger.
func New(handler Handler, maxClients int, logger *slog.Logger) *Server {
	return &Server{handler: handler, maxClients: maxClients, logger: logger}
}

const (
	// reservedFiles is the number of file descriptors that clients can't use.
	reservedFiles = 32
	// filesPerClient is the number of file descriptors that a client needs: its
	// connection, and three directories while an upload renames its file.
	filesPerClient = 4
)

// MaxClients returns how many clients the process has enough file descriptors for.
func MaxClients() (int, error) {
	var files syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &files); err != nil {
		return 0, err
	}
	return maxClients(files.Cur)
}

func maxClients(files uint64) (int, error) {
	const minFiles = reservedFiles + filesPerClient
	if files < minFiles {
		return 0, fmt.Errorf("the limit of %d open files is too low, need at least %d", files, minFiles)
	}
	return int(min(files, math.MaxInt32)-reservedFiles) / filesPerClient, nil
}

const (
	// acceptRetryDelay gives the system time to free resources after a failed accept.
	acceptRetryDelay = 50 * time.Millisecond
	// shutdownGrace is how long running responses can take after the server starts
	// to stop.
	shutdownGrace = 5 * time.Second
)

// Serve answers the clients that connect to listener until ctx is canceled, or until
// the listener closes, which is an error. Before it returns, it closes the listener
// and disconnects the clients, but gives running responses a few seconds to finish.
//
// More clients than the limit wait until another one leaves.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	defer context.AfterFunc(ctx, func() { listener.Close() })()
	defer listener.Close()

	clientsCtx, stopClients := context.WithCancel(ctx)
	var clients sync.WaitGroup
	defer clients.Wait()
	defer stopClients()
	slots := make(chan struct{}, s.maxClients)
	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		conn, err := s.accept(listener)
		if ctx.Err() != nil {
			if err == nil {
				conn.Close()
			}
			return nil
		}
		if err != nil {
			return err
		}
		clients.Go(func() {
			defer func() { <-slots }()
			if err := s.serveConn(clientsCtx, conn); err != nil {
				s.logger.Info("lose connection", "client", conn.RemoteAddr(), "error", err)
			}
		})
	}
}

// accept returns the next client. It returns an error only if the listener is closed.
func (s *Server) accept(listener net.Listener) (net.Conn, error) {
	for {
		conn, err := listener.Accept()
		if err == nil || errors.Is(err, net.ErrClosed) {
			return conn, err
		}
		s.logger.Error("accept connection", "error", err)
		time.Sleep(acceptRetryDelay)
	}
}
