package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Disdemon/DokForge/internal/files"
)

// The files in a service's running container, for the dashboard's Files
// tab. Like the Data tab, each request is a short terminal session without
// a terminal. A service with replicas shows its first one's files. See
// docs/adr/0069-file-browser.md.

const (
	// filesWait is how long a look or a small change may take.
	filesWait = 45 * time.Second
	// FileTransfer is how long an upload or a download may take.
	FileTransfer = 30 * time.Minute
)

// filesOf returns how to run a command in the service's container, and the
// paths of its volumes.
func (cp *ControlPlane) filesOf(ctx context.Context, project, env, name string) (files.Run, []string, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return nil, nil, err
	}
	var volumes []string
	for _, v := range svc.Spec.Volumes {
		volumes = append(volumes, v.Path)
	}
	return func(ctx context.Context, command []string, in io.Reader, out io.Writer) (int, error) {
		code, err := cp.stream(ctx, project, env, name, command, in, out)
		if errors.Is(err, context.DeadlineExceeded) {
			err = unavailableError{"it took too long, so DokForge stopped waiting"}
		}
		return code, err
	}, volumes, nil
}

// fileError is a files.Error as one of the control plane's.
type fileError struct {
	err *files.Error
	is  error
}

func (e *fileError) Error() string        { return e.err.Message }
func (e *fileError) Is(target error) bool { return target == e.is }
func (e *fileError) Unwrap() error        { return e.err }

func filesErr(err error) error {
	var e *files.Error
	if !errors.As(err, &e) {
		return err
	}
	is := ErrUnavailable
	switch e.Code {
	case files.CodeInvalid:
		is = ErrInvalidArgument
	case files.CodeMissing:
		is = ErrNotFound
	case files.CodeDenied:
		is = ErrForbidden
	case files.CodeExists, files.CodeChanged:
		is = ErrConflict
	}
	return &fileError{e, is}
}

// ListFiles returns what a folder holds. With no path it is the first
// volume, or without one the folder the app starts in.
func (cp *ControlPlane) ListFiles(ctx context.Context, project, env, name, path string) (files.Listing, error) {
	ctx, cancel := context.WithTimeout(ctx, filesWait)
	defer cancel()
	run, volumes, err := cp.filesOf(ctx, project, env, name)
	if err != nil {
		return files.Listing{}, err
	}
	if path == "" && len(volumes) > 0 {
		path = volumes[0]
	}
	out, err := files.List(ctx, run, path)
	return out, filesErr(err)
}

// ReadFile returns a file's text.
func (cp *ControlPlane) ReadFile(ctx context.Context, project, env, name, path string) (files.Content, error) {
	ctx, cancel := context.WithTimeout(ctx, filesWait)
	defer cancel()
	run, _, err := cp.filesOf(ctx, project, env, name)
	if err != nil {
		return files.Content{}, err
	}
	out, err := files.Read(ctx, run, path)
	return out, filesErr(err)
}

// WriteFile puts size bytes of in into a file, and returns its new version.
// See files.Write.
func (cp *ControlPlane) WriteFile(ctx context.Context, project, env, name, path, version string, size int64, in io.Reader) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, FileTransfer)
	defer cancel()
	run, _, err := cp.filesOf(ctx, project, env, name)
	if err != nil {
		return "", err
	}
	out, err := files.Write(ctx, run, path, version, size, in)
	return out, filesErr(err)
}

// FetchFile sends a file, or a folder as an archive. See files.Fetch.
func (cp *ControlPlane) FetchFile(ctx context.Context, project, env, name, path string, start func(files.Download) io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, FileTransfer)
	defer cancel()
	run, _, err := cp.filesOf(ctx, project, env, name)
	if err != nil {
		return err
	}
	return filesErr(files.Fetch(ctx, run, path, start))
}

// FileChange is a folder to make, or a file or folder to move or delete.
type FileChange struct {
	// Action is folder, move or delete.
	Action string `json:"action"`
	Path   string `json:"path"`
	// To is where move puts it.
	To string `json:"to,omitempty"`
}

// ChangeFiles makes a folder, or moves or deletes a file or folder.
func (cp *ControlPlane) ChangeFiles(ctx context.Context, project, env, name string, c FileChange) error {
	ctx, cancel := context.WithTimeout(ctx, filesWait)
	defer cancel()
	run, volumes, err := cp.filesOf(ctx, project, env, name)
	if err != nil {
		return err
	}
	switch c.Action {
	case "folder":
		err = files.MakeFolder(ctx, run, c.Path)
	case "move":
		err = files.Move(ctx, run, c.Path, c.To, volumes)
	case "delete":
		err = files.Delete(ctx, run, c.Path, volumes)
	default:
		return &invalidArgError{fmt.Errorf("%q is not something to do with a file: folder, move or delete", c.Action)}
	}
	return filesErr(err)
}
