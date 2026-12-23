// Command file-server shares a directory over HTTP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/thirathawat/file-server/internal/files"
	"github.com/thirathawat/file-server/internal/server"
)

type config struct {
	listen string
	dir    string
	access files.Access
}

func main() {
	cfg, err := parseConfig(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "file-server:", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("stop", "error", err)
		os.Exit(1)
	}
}

// parseConfig reads command-line arguments. If they ask for help, it writes the usage
// to output.
func parseConfig(args []string, output io.Writer) (config, error) {
	var cfg config
	flags := flag.NewFlagSet("file-server", flag.ContinueOnError)
	// The caller reports errors, so only a request for help prints here.
	flags.SetOutput(io.Discard)
	flags.StringVar(&cfg.listen, "listen", "127.0.0.1:8080", "accept clients on this `host:port`")
	flags.StringVar(&cfg.dir, "dir", ".", "share the files in this `directory`")
	writable := flags.Bool("writable", false, "let clients create and replace files")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(output)
			flags.Usage()
		}
		return config{}, err
	}
	if flags.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *writable {
		cfg.access = files.Writable
	}
	return cfg, nil
}

// run serves clients until ctx is canceled or the server fails.
func run(ctx context.Context, cfg config, logger *slog.Logger) (err error) {
	maxClients, err := server.MaxClients()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(cfg.dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	listener, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return err
	}
	logger.Info("accept clients", "directory", cfg.dir, "address", listener.Addr().String())
	return server.New(files.New(root, cfg.access, logger).Respond, maxClients, logger).Serve(ctx, listener)
}
