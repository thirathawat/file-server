// Package files answers requests for the files of a directory.
package files

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/thirathawat/file-server/internal/http1"
)

// Directory shares the files in a directory and its subdirectories.
type Directory struct {
	root   *os.Root
	logger *slog.Logger
}

// New returns a directory that shares the files in root. It logs problems with files
// to logger.
func New(root *os.Root, logger *slog.Logger) *Directory {
	return &Directory{root: root, logger: logger}
}

// Respond returns the response to a request. It's safe for concurrent use.
func (d *Directory) Respond(req *http1.Request) *http1.Response {
	if allowed := []string{"GET", "HEAD"}; !slices.Contains(allowed, req.Method) {
		resp := http1.ErrorResponse(http1.StatusMethodNotAllowed)
		resp.Header.Set("Allow", strings.Join(allowed, ", "))
		return resp
	}
	resp, err := d.response(req)
	if err != nil {
		return d.errorResponse(req, err)
	}
	return resp
}

func (d *Directory) response(req *http1.Request) (*http1.Response, error) {
	if req.Path == "/" {
		return d.directoryResponse(".", req.Path)
	}
	name, isDirectory := strings.CutSuffix(strings.TrimPrefix(req.Path, "/"), "/")
	if !fs.ValidPath(name) || name == "." {
		return nil, fs.ErrNotExist
	}
	if isDirectory {
		return d.directoryResponse(name, req.Path)
	}
	file, info, err := d.open(name)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		// Links in a directory are relative to a path that ends with a slash.
		location := &url.URL{Path: req.Path + "/"}
		resp := http1.ErrorResponse(http1.StatusMovedPermanently)
		resp.Header.Set("Location", location.String())
		return resp, file.Close()
	}
	return fileResponse(file, info), nil
}

// directoryResponse returns the index.html of a directory, or else a listing.
func (d *Directory) directoryResponse(name, urlPath string) (*http1.Response, error) {
	index, info, err := d.open(path.Join(name, "index.html"))
	if err == nil && !info.IsDir() {
		return fileResponse(index, info), nil
	}
	if err == nil {
		err = index.Close()
	}
	if err != nil && !isNotFound(err) {
		return nil, err
	}
	directory, _, err := d.open(name)
	if err != nil {
		return nil, err
	}
	// This fails with ENOTDIR if it's another kind of file.
	resp, err := listingResponse(directory, urlPath)
	return resp, errors.Join(err, directory.Close())
}

// open opens a regular file or a directory. Other files don't exist for clients.
func (d *Directory) open(name string) (*os.File, fs.FileInfo, error) {
	// Without O_NONBLOCK, opening a named pipe waits for a writer.
	file, err := d.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() && !info.IsDir() {
		err = fs.ErrNotExist
	}
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	return file, info, nil
}

// fileResponse returns a response that owns file.
func fileResponse(file *os.File, info fs.FileInfo) *http1.Response {
	return &http1.Response{
		Status:  http1.StatusOK,
		Header:  textproto.MIMEHeader{"Content-Type": {contentType(info.Name())}},
		Content: &fileContent{file: file, length: info.Size()},
	}
}

func contentType(name string) string {
	if byExtension := mime.TypeByExtension(path.Ext(name)); byExtension != "" {
		return byExtension
	}
	return "application/octet-stream"
}

func (d *Directory) errorResponse(req *http1.Request, err error) *http1.Response {
	switch {
	case isNotFound(err):
		return http1.ErrorResponse(http1.StatusNotFound)
	case errors.Is(err, fs.ErrPermission):
		return http1.ErrorResponse(http1.StatusForbidden)
	}
	d.logger.Error("answer request", "method", req.Method, "path", req.Path, "error", err)
	return http1.ErrorResponse(http1.StatusInternalServerError)
}

// isNotFound reports whether err means that no file has the requested name.
func isNotFound(err error) bool {
	targets := []error{
		fs.ErrNotExist, syscall.ENOTDIR, syscall.EINVAL, syscall.ENAMETOOLONG, syscall.ELOOP,
		// Linux and macOS return these for sockets.
		syscall.ENXIO, syscall.EOPNOTSUPP,
	}
	for _, target := range targets {
		if errors.Is(err, target) {
			return true
		}
	}
	// os.Root has no exported error for a link out of the directory. It's the only one
	// that doesn't come from the system.
	var pathError *fs.PathError
	var systemError syscall.Errno
	return errors.As(err, &pathError) && !errors.As(err, &systemError) && !errors.Is(err, fs.ErrClosed)
}

// fileContent is the content of a file, up to its length when the response started.
type fileContent struct {
	file   *os.File
	length int64
}

// Length implements http1.Content.
func (c *fileContent) Length() int64 {
	return c.length
}

// WriteTo implements http1.Content.
func (c *fileContent) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, io.LimitReader(c.file, c.length))
}

// Close implements http1.Content.
func (c *fileContent) Close() error {
	return c.file.Close()
}
