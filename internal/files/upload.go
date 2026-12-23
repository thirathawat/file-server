package files

import (
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/thirathawat/file-server/internal/http1"
)

var (
	// errNotFile means that an upload can't have the requested name, because the name
	// is invalid or belongs to something else than a regular file.
	errNotFile         = errors.New("not the name of a regular file")
	errConditionFailed = errors.New("condition of the request failed")
)

// store stores the body of req in the requested file. Until the whole body is there,
// the file keeps its old content.
func (d *Directory) store(req *http1.Request) (*http1.Response, error) {
	name := strings.TrimPrefix(req.Path, "/")
	if !fs.ValidPath(name) || name == "." {
		return nil, errNotFile
	}
	if len(req.Header.Values("Content-Range")) > 0 {
		// The body is only a part of the file.
		return http1.StatusResponse(http1.StatusBadRequest), nil
	}
	// The client gets most errors before it sends a large body for nothing.
	old, err := d.findStored(req, name)
	if err != nil {
		return nil, err
	}

	temporary := path.Join(path.Dir(name), ".upload-"+rand.Text())
	permissions := fs.FileMode(0o644)
	if old != nil {
		permissions = old.Mode().Perm()
	}
	file, err := d.root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, permissions)
	if err != nil {
		return nil, err
	}
	err = errors.Join(receive(file, req.Body), file.Close())
	if err == nil {
		old, err = d.replace(req, temporary, name)
	}
	if err != nil {
		if removeErr := d.root.Remove(temporary); removeErr != nil {
			d.logger.Error("remove temporary file", "path", temporary, "error", removeErr)
		}
		return nil, err
	}
	if old == nil {
		return http1.StatusResponse(http1.StatusCreated), nil
	}
	return &http1.Response{Status: http1.StatusNoContent}, nil
}

// findStored returns the file that an upload to name replaces, or nil if there is none.
// The error is errConditionFailed if the conditions of req don't allow the upload.
func (d *Directory) findStored(req *http1.Request, name string) (fs.FileInfo, error) {
	var info fs.FileInfo
	// Replacing a file needs no permission to write to it, but opening it does.
	file, err := d.root.OpenFile(name, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		info, err = file.Stat()
		if err == nil && !info.Mode().IsRegular() {
			err = errNotFile
		}
		err = errors.Join(err, file.Close())
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if !allowsUpload(req, info) {
		return nil, errConditionFailed
	}
	return info, nil
}

func receive(file *os.File, body *http1.Body) error {
	if _, err := io.Copy(file, body); err != nil {
		return err
	}
	// Otherwise, a power failure can leave an empty file instead of the old one.
	return file.Sync()
}

// replace renames temporary to name, with the permissions of the file that has the name.
// It returns that file, or nil if there is none.
func (d *Directory) replace(req *http1.Request, temporary, name string) (fs.FileInfo, error) {
	d.replacing.Lock()
	defer d.replacing.Unlock()
	// The file can have changed since the upload started.
	old, err := d.findStored(req, name)
	if err != nil {
		return nil, err
	}
	if old != nil {
		if err := d.root.Chmod(temporary, old.Mode().Perm()); err != nil {
			return nil, err
		}
	}
	return old, d.root.Rename(temporary, name)
}

func (d *Directory) uploadErrorResponse(req *http1.Request, err error) *http1.Response {
	var invalid *http1.RequestError
	bodyErr := req.Body.Err()
	switch {
	case errors.As(bodyErr, &invalid):
		return http1.StatusResponse(invalid.Status)
	case bodyErr != nil:
		// The client left or was silent for too long.
		return http1.StatusResponse(http1.StatusRequestTimeout)
	case errors.Is(err, errConditionFailed):
		return http1.StatusResponse(http1.StatusPreconditionFailed)
	case errors.Is(err, errNotFile), errors.Is(err, syscall.EISDIR), isNotFound(err),
		errors.Is(err, syscall.ETXTBSY): // Linux doesn't let anyone write to a running program.
		return http1.StatusResponse(http1.StatusConflict)
	}
	return d.errorResponse(req, err)
}
