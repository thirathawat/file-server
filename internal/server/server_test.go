package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thirathawat/file-server/internal/http1"
)

// echoPath answers each request with its path, and doesn't read its body.
func echoPath(req *http1.Request) *http1.Response {
	return &http1.Response{Status: http1.StatusOK, Content: http1.Text(req.Path)}
}

// echoBody answers each request with its body.
func echoBody(req *http1.Request) *http1.Response {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return http1.StatusResponse(http1.StatusBadRequest)
	}
	return &http1.Response{Status: http1.StatusOK, Content: http1.Text(body)}
}

// pipeListener connects clients in memory, so that synctest controls their time.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	close  func()
	// canHalfClose makes the server wait for clients to leave, as on a real network.
	canHalfClose bool
}

func newPipeListener() *pipeListener {
	closed := make(chan struct{})
	return &pipeListener{conns: make(chan net.Conn), closed: closed, close: sync.OnceFunc(func() { close(closed) })}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.close()
	return nil
}

func (l *pipeListener) Addr() net.Addr { return nil }

func (l *pipeListener) dial(t *testing.T) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close() })
	if l.canHalfClose {
		server = halfClosingConn{server}
	}
	l.conns <- server
	return client
}

// halfClosingConn accepts CloseWrite, but the client can't see it.
type halfClosingConn struct {
	net.Conn
}

func (halfClosingConn) CloseWrite() error { return nil }

// start serves clients of listener until the test ends or stop is called. The channel
// has the result of Serve.
func start(t *testing.T, handler Handler, maxClients int, listener net.Listener) (stop func(), result <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	var serving sync.WaitGroup
	serving.Go(func() {
		done <- New(handler, maxClients, slog.New(slog.DiscardHandler)).Serve(ctx, listener)
	})
	t.Cleanup(func() {
		cancel()
		serving.Wait()
	})
	return cancel, done
}

// startTCP serves handler on a real network connection, and returns its address.
func startTCP(t *testing.T, handler Handler) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	start(t, handler, 10, listener)
	return listener.Addr().String()
}

func dialTCP(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func send(t *testing.T, conn net.Conn, text string) {
	t.Helper()
	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatalf("send %.50q: %v", text, err)
	}
}

// sendSlowly sends a byte every second until the connection or the duration ends.
func sendSlowly(conn net.Conn, duration time.Duration) {
	for range duration / time.Second {
		if _, err := io.WriteString(conn, "G"); err != nil {
			return
		}
		time.Sleep(time.Second)
	}
}

// receive reads a response to a GET request, and its body.
func receive(t *testing.T, r *bufio.Reader) (*http.Response, string) {
	t.Helper()
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err := errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, string(body)
}

func get(path string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: a\r\n\r\n"
}

func TestAnswersRequestsInOrder(t *testing.T) {
	conn := dialTCP(t, startTCP(t, echoPath))
	r := bufio.NewReader(conn)
	send(t, conn, get("/a")+get("/b"))
	for _, want := range []string{"/a", "/b"} {
		if resp, body := receive(t, r); body != want || resp.Close {
			t.Errorf("response = %q, Close = %t, want %q on an open connection", body, resp.Close, want)
		}
	}
	send(t, conn, get("/c"))
	if _, body := receive(t, r); body != "/c" {
		t.Errorf("response = %q after a pause, want /c", body)
	}
}

func TestClosesConnection(t *testing.T) {
	tests := []struct {
		name    string
		request string
		want    int
	}{
		{"client asks for it", "GET /a HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n", http.StatusOK},
		{"invalid request", "GET /a\r\n\r\n", http.StatusBadRequest},
		{"unsupported version", "GET /a HTTP/3.0\r\nHost: a\r\n\r\n", http.StatusHTTPVersionNotSupported},
		{"body that the handler doesn't read", "GET /a HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\n", http.StatusOK},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			conn := dialTCP(t, startTCP(t, echoPath))
			r := bufio.NewReader(conn)
			// The server must not take what follows as another request.
			send(t, conn, test.request+get("/next"))
			resp, _ := receive(t, r)
			if resp.StatusCode != test.want || !resp.Close {
				t.Errorf("response = %s, Close = %t, want status %d and Close", resp.Status, resp.Close, test.want)
			}
			if rest, err := io.ReadAll(r); err != nil || len(rest) > 0 {
				t.Errorf("after the response got %q, %v, want the end of the connection", rest, err)
			}
		})
	}
}

func TestDeliversResponseWhileClientSends(t *testing.T) {
	conn := dialTCP(t, startTCP(t, echoPath))
	const size = 16 << 20
	send(t, conn, fmt.Sprintf("PUT /a HTTP/1.1\r\nHost: a\r\nContent-Length: %d\r\n\r\n", size))
	// Closing a connection with unread data resets it, and the client loses the response.
	send(t, conn, strings.Repeat("a", size))
	if _, body := receive(t, bufio.NewReader(conn)); body != "/a" {
		t.Errorf("response = %q, want /a", body)
	}
}

func TestAsksForBodyOnlyIfHandlerReadsIt(t *testing.T) {
	const head = "PUT /a HTTP/1.1\r\nHost: a\r\nExpect: 100-continue\r\nContent-Length: 5\r\n\r\n"

	conn := dialTCP(t, startTCP(t, echoBody))
	r := bufio.NewReader(conn)
	send(t, conn, head)
	if resp, _ := receive(t, r); resp.StatusCode != http.StatusContinue {
		t.Errorf("first response = %s, want 100", resp.Status)
	}
	send(t, conn, "hello")
	if resp, body := receive(t, r); resp.StatusCode != http.StatusOK || body != "hello" || resp.Close {
		t.Errorf("response = %s %q, Close = %t, want 200 hello on an open connection", resp.Status, body, resp.Close)
	}

	conn = dialTCP(t, startTCP(t, echoPath))
	send(t, conn, head)
	if resp, _ := receive(t, bufio.NewReader(conn)); resp.StatusCode != http.StatusOK || !resp.Close {
		t.Errorf("response = %s, Close = %t, want 200 and Close without a body", resp.Status, resp.Close)
	}
}

func TestDropsSilentClient(t *testing.T) {
	tests := []struct {
		name string
		sent string
	}{
		{"before a request", ""},
		{"in a head", "GET / HT"},
		{"after a response", get("/")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				listener := newPipeListener()
				start(t, echoPath, 1, listener)
				conn := listener.dial(t)
				began := time.Now()
				send(t, conn, test.sent)
				if _, err := io.Copy(io.Discard, conn); err != nil {
					t.Errorf("connection ended with %v, want it closed", err)
				}
				if elapsed := time.Since(began); elapsed != clientTimeout {
					t.Errorf("connection ended after %v, want %v", elapsed, clientTimeout)
				}
			})
		})
	}
}

func TestDropsClientThatDelaysHead(t *testing.T) {
	for _, answered := range []int{0, 1} {
		t.Run(fmt.Sprintf("after %d responses", answered), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				listener := newPipeListener()
				start(t, echoPath, 1, listener)
				conn := listener.dial(t)
				r := bufio.NewReader(conn)
				for range answered {
					send(t, conn, get("/"))
					receive(t, r)
				}
				// The wait for a request doesn't count.
				time.Sleep(clientTimeout - time.Second)
				began := time.Now()
				var sending sync.WaitGroup
				sending.Go(func() { sendSlowly(conn, 2*clientTimeout) })
				if _, err := io.Copy(io.Discard, r); err != nil {
					t.Errorf("connection ended with %v, want it closed", err)
				}
				if elapsed := time.Since(began); elapsed != clientTimeout {
					t.Errorf("connection ended after %v, want %v", elapsed, clientTimeout)
				}
				sending.Wait()
			})
		})
	}
}

func TestServesSlowClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const pause = clientTimeout - time.Second
		listener := newPipeListener()
		start(t, echoBody, 1, listener)
		conn := listener.dial(t)
		send(t, conn, "PUT / HTTP/1.1\r\nHost: a\r\nContent-Length: 200000\r\n\r\n")
		part := strings.Repeat("a", 50_000)
		for range 4 {
			time.Sleep(pause)
			send(t, conn, part)
		}
		var received int
		buf := make([]byte, 20_000)
		for received < 200_000 {
			time.Sleep(pause / 2)
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("read error = %v after %d bytes", err, received)
			}
			received += n
		}
	})
}

// sliceContent writes its bytes with one call.
type sliceContent []byte

func (c sliceContent) Length() int64 { return int64(len(c)) }

func (c sliceContent) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(c)
	return int64(n), err
}

func (c sliceContent) Close() error { return nil }

func TestServesSlowClientOneLargeSlice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size = 200_000
		listener := newPipeListener()
		start(t, func(*http1.Request) *http1.Response {
			return &http1.Response{Status: http1.StatusOK, Content: sliceContent(make([]byte, size))}
		}, 1, listener)
		conn := listener.dial(t)
		send(t, conn, get("/"))
		buf := make([]byte, 20_000)
		for received := 0; received < size; {
			time.Sleep(clientTimeout/2 - time.Second)
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("read error = %v after %d bytes", err, received)
			}
			received += n
		}
	})
}

func TestHangsUpOnClientThatKeepsSending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		listener.canHalfClose = true
		start(t, echoPath, 1, listener)
		conn := listener.dial(t)
		send(t, conn, "GET / HTTP/1.1\r\nHost: a\r\nConnection: close\r\n\r\n")
		r := bufio.NewReader(conn)
		receive(t, r)
		began := time.Now()
		var sending sync.WaitGroup
		sending.Go(func() { sendSlowly(conn, 2*hangUpTimeout) })
		if _, err := io.Copy(io.Discard, r); err != nil {
			t.Errorf("connection ended with %v, want it closed", err)
		}
		if elapsed := time.Since(began); elapsed != hangUpTimeout {
			t.Errorf("connection ended after %v, want %v", elapsed, hangUpTimeout)
		}
		sending.Wait()
	})
}

func TestDropsClientThatStopsInBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		start(t, echoBody, 1, listener)
		conn := listener.dial(t)
		began := time.Now()
		send(t, conn, "PUT / HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\n\r\nhell")
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Errorf("connection ended with %v, want it closed", err)
		}
		if elapsed := time.Since(began); elapsed != clientTimeout {
			t.Errorf("connection ended after %v, want %v", elapsed, clientTimeout)
		}
	})
}

func TestDropsClientThatDoesNotReceive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		start(t, echoPath, 1, listener)
		conn := listener.dial(t)
		send(t, conn, get("/"))
		time.Sleep(clientTimeout + time.Second)
		if n, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("Read() = %d, %v, want a closed connection", n, err)
		}
	})
}

func TestLimitsClients(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		start(t, echoPath, 2, listener)
		first := listener.dial(t)
		listener.dial(t)

		third, server := net.Pipe()
		t.Cleanup(func() { third.Close() })
		var dialing sync.WaitGroup
		dialing.Go(func() { listener.conns <- server })
		accepted := make(chan struct{})
		dialing.Go(func() {
			send(t, third, get("/third"))
			close(accepted)
		})
		synctest.Wait()
		select {
		case <-accepted:
			t.Error("server accepted a third client, want 2 at most")
		default:
		}

		first.Close()
		if _, body := receive(t, bufio.NewReader(third)); body != "/third" {
			t.Errorf("response = %q after another client left, want /third", body)
		}
		dialing.Wait()
	})
}

func TestStops(t *testing.T) {
	t.Run("idle clients", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			listener := newPipeListener()
			stop, result := start(t, echoPath, 2, listener)
			fresh, used := listener.dial(t), listener.dial(t)
			send(t, used, get("/"))
			r := bufio.NewReader(used)
			receive(t, r)
			synctest.Wait()

			began := time.Now()
			stop()
			for _, client := range []io.Reader{fresh, r} {
				if _, err := io.ReadAll(client); err != nil {
					t.Errorf("connection ended with %v, want it closed", err)
				}
			}
			if err := <-result; err != nil {
				t.Errorf("Serve() error = %v, want nil", err)
			}
			if elapsed := time.Since(began); elapsed != 0 {
				t.Errorf("Serve() took %v to stop, want no wait", elapsed)
			}
		})
	})

	t.Run("running response", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			handler := func(req *http1.Request) *http1.Response {
				time.Sleep(shutdownGrace / 2)
				return echoPath(req)
			}
			listener := newPipeListener()
			stop, result := start(t, handler, 1, listener)
			conn := listener.dial(t)
			send(t, conn, get("/a"))
			synctest.Wait()
			stop()
			if resp, body := receive(t, bufio.NewReader(conn)); body != "/a" || !resp.Close {
				t.Errorf("response = %q, Close = %t, want /a and Close", body, resp.Close)
			}
			if err := <-result; err != nil {
				t.Errorf("Serve() error = %v, want nil", err)
			}
		})
	})

	t.Run("response in transit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			listener := newPipeListener()
			listener.canHalfClose = true
			stop, _ := start(t, echoPath, 1, listener)
			conn := listener.dial(t)
			send(t, conn, get("/a"))
			synctest.Wait()
			stop()
			synctest.Wait()
			receive(t, bufio.NewReader(conn))
			synctest.Wait()
			// The server still reads, so that it doesn't reset the connection.
			send(t, conn, get("/b"))
		})
	})

	t.Run("stuck client", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			listener := newPipeListener()
			stop, result := start(t, echoPath, 1, listener)
			conn := listener.dial(t)
			send(t, conn, get("/a"))
			synctest.Wait()
			began := time.Now()
			stop()
			if err := <-result; err != nil {
				t.Errorf("Serve() error = %v, want nil", err)
			}
			if elapsed := time.Since(began); elapsed != shutdownGrace {
				t.Errorf("Serve() took %v to stop, want %v", elapsed, shutdownGrace)
			}
		})
	})
}

func TestServeReportsClosedListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		_, result := start(t, echoPath, 2, listener)
		listener.dial(t) // Stays idle.
		synctest.Wait()
		began := time.Now()
		listener.close()
		if err := <-result; !errors.Is(err, net.ErrClosed) {
			t.Errorf("Serve() error = %v, want %v", err, net.ErrClosed)
		}
		if elapsed := time.Since(began); elapsed != 0 {
			t.Errorf("Serve() took %v to stop, want no wait", elapsed)
		}
	})
}

// failingListener fails once before it accepts clients.
type failingListener struct {
	net.Listener
	hasFailed bool
}

func (l *failingListener) Accept() (net.Conn, error) {
	if !l.hasFailed {
		l.hasFailed = true
		return nil, errors.New("too many open files")
	}
	return l.Listener.Accept()
}

func TestServeContinuesAfterFailedAccept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := newPipeListener()
		start(t, echoPath, 1, &failingListener{Listener: listener})
		conn := listener.dial(t)
		send(t, conn, get("/a"))
		if _, body := receive(t, bufio.NewReader(conn)); body != "/a" {
			t.Errorf("response = %q, want /a", body)
		}
	})
}

func TestMaxClients(t *testing.T) {
	tests := []struct {
		files uint64
		want  int // 0 if the limit is too low.
	}{
		{0, 0},
		{35, 0},
		{36, 1},
		{256, 56},
		{math.MaxUint64, (math.MaxInt32 - 32) / 4},
	}
	for _, test := range tests {
		got, err := maxClients(test.files)
		if got != test.want || (err != nil) != (test.want == 0) {
			t.Errorf("maxClients(%d) = %d, %v, want %d", test.files, got, err, test.want)
		}
	}
	if got, err := MaxClients(); err != nil || got < 1 {
		t.Errorf("MaxClients() = %d, %v, want at least 1", got, err)
	}
}
