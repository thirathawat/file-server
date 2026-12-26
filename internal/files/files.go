// Package files answers requests for the files of a directory.
package files

import (
	"errors"
	"fmt"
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
	"sync"
	"syscall"

	"github.com/thirathawat/file-server/internal/http1"
)

// Directory shares the files in a directory and its subdirectories.
type Directory struct {
	root   *os.Root
	access Access
	logger *slog.Logger
	// replacing makes uploads take turns to check their conditions and replace a file.
	// Other programs can still change the file in between.
	replacing sync.Mutex
}

// Access is what clients can do with a directory.
type Access int

// The kinds of access.
const (
	ReadOnly Access = iota
	// Writable lets clients also create and replace files.
	Writable
)

// New returns a directory that shares the files in root. It logs problems with files
// to logger.
func New(root *os.Root, access Access, logger *slog.Logger) *Directory {
	return &Directory{root: root, access: access, logger: logger}
}

// Respond returns the response to a request. It's safe for concurrent use.
func (d *Directory) Respond(req *http1.Request) *http1.Response {
	allowed := []string{"GET", "HEAD"}
	if d.access == Writable {
		allowed = append(allowed, "PUT")
	}
	if !slices.Contains(allowed, req.Method) {
		resp := http1.StatusResponse(http1.StatusMethodNotAllowed)
		resp.Header.Set("Allow", strings.Join(allowed, ", "))
		return resp
	}
	if req.Method == "PUT" {
		resp, err := d.store(req)
		if err != nil {
			return d.uploadErrorResponse(req, err)
		}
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
		return d.directoryResponse(req, ".")
	}
	name, isDirectory := strings.CutSuffix(strings.TrimPrefix(req.Path, "/"), "/")
	if !fs.ValidPath(name) || name == "." {
		return nil, fs.ErrNotExist
	}
	if isDirectory {
		return d.directoryResponse(req, name)
	}
	file, info, err := d.open(name)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		// Links in a directory are relative to a path that ends with a slash.
		location := &url.URL{Path: req.Path + "/"}
		resp := http1.StatusResponse(http1.StatusMovedPermanently)
		resp.Header.Set("Location", location.String())
		return resp, file.Close()
	}
	return fileResponse(req, file, info)
}

// directoryResponse returns the index.html of a directory, or else a listing.
func (d *Directory) directoryResponse(req *http1.Request, name string) (*http1.Response, error) {
	index, info, err := d.open(path.Join(name, "index.html"))
	if err == nil && !info.IsDir() {
		return fileResponse(req, index, info)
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
	resp, err := listingResponse(directory, req.Path)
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

// fileResponse returns a response to req with the content of file. It takes over file.
func fileResponse(req *http1.Request, file *os.File, info fs.FileInfo) (*http1.Response, error) {
	fileType := contentType(info.Name())
	canCompress := isCompressible(fileType)
	// A client that asks for a range usually has a part of the uncompressed file.
	isCompressed := canCompress && len(req.Header.Values("Range")) == 0 && prefersGzip(req)
	current := newVersion(info)
	if isCompressed {
		current = current.compressed()
	}
	header := textproto.MIMEHeader{
		"Etag":          {current.tag},
		"Last-Modified": {current.lastModified()},
	}
	if canCompress {
		header.Set("Vary", "Accept-Encoding")
	}
	status := current.evaluateConditions(req)
	if status == http1.StatusNotModified {
		return &http1.Response{Status: status, Header: header}, file.Close()
	}
	if status != http1.StatusOK {
		return http1.StatusResponse(status), file.Close()
	}

	header.Set("Content-Type", fileType)
	size := info.Size()
	sent := byteRange{length: size}
	if isCompressed {
		header.Set("Content-Encoding", "gzip")
		return &http1.Response{
			Status:  status,
			Header:  header,
			Content: &gzipContent{fileContent{file: file, sent: sent}},
		}, nil
	}

	header.Set("Accept-Ranges", "bytes")
	if part, ok := requestedRange(req, current, size); ok {
		if part.length == 0 {
			resp := http1.StatusResponse(http1.StatusRangeNotSatisfiable)
			resp.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			return resp, file.Close()
		}
		status, sent = http1.StatusPartialContent, part
		header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", part.start, part.start+part.length-1, size))
	}
	return &http1.Response{Status: status, Header: header, Content: &fileContent{file: file, sent: sent}}, nil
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
		return http1.StatusResponse(http1.StatusNotFound)
	case errors.Is(err, fs.ErrPermission):
		return http1.StatusResponse(http1.StatusForbidden)
	}
	d.logger.Error("answer request", "method", req.Method, "path", req.Path, "error", err)
	return http1.StatusResponse(http1.StatusInternalServerError)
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

// fileContent is a range of a file. If the file grows after the response started, the
// range stays the same.
type fileContent struct {
	file *os.File
	sent byteRange
}

// Length implements http1.Content.
func (c *fileContent) Length() int64 {
	return c.sent.length
}

// WriteTo implements http1.Content.
func (c *fileContent) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, io.NewSectionReader(c.file, c.sent.start, c.sent.length))
}

// Close implements http1.Content.
func (c *fileContent) Close() error {
	return c.file.Close()
}
