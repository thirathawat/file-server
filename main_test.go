package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/thirathawat/file-server/internal/files"
)

const (
	testTimeout = 10 * time.Second
	runServer   = "FILE_SERVER_TEST_MAIN" // Environment variable that makes the test binary run as the server.
)

// TestMain lets the test binary run as the server, so that tests can start and signal
// a real process.
func TestMain(m *testing.M) {
	if os.Getenv(runServer) != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func serverCommand(arguments ...string) *exec.Cmd {
	command := exec.Command(os.Args[0], arguments...)
	command.Env = append(os.Environ(), runServer+"=1")
	return command
}

type process struct {
	*exec.Cmd
	url string
}

// startProcess runs the server on a free port and waits until it accepts clients.
func startProcess(t *testing.T, arguments ...string) *process {
	t.Helper()
	command := serverCommand(append([]string{"-listen", "127.0.0.1:0"}, arguments...)...)
	stderr, err := command.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState != nil {
			return
		}
		if err := command.Process.Kill(); err != nil {
			t.Error(err)
		}
		if err := command.Wait(); command.ProcessState == nil {
			t.Error(err)
		}
	})
	log := bufio.NewReader(stderr)
	for {
		line, err := log.ReadString('\n')
		if err != nil {
			t.Fatalf("server stopped before it was ready: %v", err)
		}
		if _, address, ok := strings.Cut(strings.TrimSpace(line), "address="); ok {
			return &process{Cmd: command, url: "http://" + address}
		}
	}
}

// get returns the status and the body of the file at path.
func (p *process) get(t *testing.T, path string) (int, string) {
	t.Helper()
	client := http.Client{Timeout: testTimeout}
	resp, err := client.Get(p.url + path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err := errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestServerSharesDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	large := strings.Repeat("0123456789", 1_000_000)
	if err := os.WriteFile(filepath.Join(dir, "my file"), []byte(large), 0o644); err != nil {
		t.Fatal(err)
	}
	p := startProcess(t, "-dir", dir)
	if status, body := p.get(t, "/my%20file"); status != http.StatusOK || body != large {
		t.Errorf("GET /my%%20file = %d with %d bytes, want 200 with %d", status, len(body), len(large))
	}
	if status, _ := p.get(t, "/missing"); status != http.StatusNotFound {
		t.Errorf("GET /missing = %d, want 404", status)
	}
}

func TestServerAcceptsUpload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	content := strings.Repeat("0123456789", 1_000_000)
	for _, test := range []struct {
		arguments []string
		want      int
	}{
		{[]string{"-dir", dir}, http.StatusMethodNotAllowed},
		{[]string{"-dir", dir, "-writable"}, http.StatusCreated},
	} {
		p := startProcess(t, test.arguments...)
		req, err := http.NewRequest(http.MethodPut, p.url+"/file", strings.NewReader(content))
		if err != nil {
			t.Fatal(err)
		}
		client := http.Client{Timeout: testTimeout}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != test.want {
			t.Errorf("PUT status = %s with %q, want %d", resp.Status, test.arguments, test.want)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "file")); err != nil || string(got) != content {
		t.Errorf("file has %d bytes, %v, want %d", len(got), err, len(content))
	}
}

func TestServerStopsOnSignal(t *testing.T) {
	for _, signal := range []os.Signal{syscall.SIGTERM, os.Interrupt} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			p := startProcess(t, "-dir", t.TempDir())
			p.get(t, "/") // Leaves an idle connection.
			if err := p.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			if err := p.Wait(); err != nil {
				t.Errorf("server exit = %v, want status 0", err)
			}
		})
	}
}

func TestServerReportsProblems(t *testing.T) {
	p := startProcess(t, "-dir", t.TempDir())
	tests := []struct {
		name      string
		arguments []string
		status    int
		message   string
	}{
		{"unknown option", []string{"-unknown"}, 2, "-unknown"},
		{"extra argument", []string{"docs"}, 2, "docs"},
		{"missing directory", []string{"-dir", filepath.Join(t.TempDir(), "missing")}, 1, "missing"},
		{"address in use", []string{"-listen", strings.TrimPrefix(p.url, "http://")}, 1, "address already in use"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, err := serverCommand(test.arguments...).CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != test.status {
				t.Errorf("server exit = %v, want status %d", err, test.status)
			}
			if !bytes.Contains(output, []byte(test.message)) {
				t.Errorf("output = %q, want it to contain %q", output, test.message)
			}
		})
	}
}

func TestParseConfig(t *testing.T) {
	var output bytes.Buffer
	got, err := parseConfig(nil, &output)
	if want := (config{listen: "127.0.0.1:8080", dir: "."}); err != nil || got != want {
		t.Errorf("parseConfig() = %+v, %v, want %+v", got, err, want)
	}
	arguments := []string{"-listen", ":80", "-dir", "docs", "-writable"}
	got, err = parseConfig(arguments, &output)
	if want := (config{listen: ":80", dir: "docs", access: files.Writable}); err != nil || got != want {
		t.Errorf("parseConfig(%q) = %+v, %v, want %+v", arguments, got, err, want)
	}
	if output.Len() > 0 {
		t.Errorf("output = %q, want none", output.String())
	}
	if _, err := parseConfig([]string{"-help"}, &output); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("parseConfig(-help) error = %v, want %v", err, flag.ErrHelp)
	}
	if !strings.Contains(output.String(), "-listen") {
		t.Errorf("help = %q, want the options", output.String())
	}
}
