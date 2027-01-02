package docker

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
)

// Info is what the daemon reports about its machine.
type Info struct {
	NCPU     int   `json:"NCPU"`
	MemTotal int64 `json:"MemTotal"`
	// DockerRootDir is where Docker keeps containers and volumes, and images
	// unless containerd does: see ImagesDir.
	DockerRootDir string `json:"DockerRootDir"`
	// DriverStatus is what the storage driver says of itself, as pairs.
	DriverStatus [][2]string `json:"DriverStatus"`
	Containerd   struct {
		Address string `json:"Address"`
	} `json:"Containerd"`
	// LoggingDriver is the log driver of containers that name none.
	LoggingDriver string `json:"LoggingDriver"`
	CgroupDriver  string `json:"CgroupDriver"`  // "systemd" or "cgroupfs"
	CgroupVersion string `json:"CgroupVersion"` // "1" or "2"
}

// ImagesDir is where images and the files of containers are. A new install of
// Docker 29 leaves them to containerd, which has a folder of its own unless
// Docker started it.
func (i Info) ImagesDir() string {
	for _, s := range i.DriverStatus {
		if s[0] == "driver-type" && strings.HasPrefix(s[1], "io.containerd.snapshotter.") &&
			strings.HasSuffix(i.Containerd.Address, "/run/containerd/containerd.sock") {
			return "/var/lib/containerd"
		}
	}
	return i.DockerRootDir
}

// Info returns the daemon's view of the machine.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var out Info
	err := c.do(ctx, http.MethodGet, "/info", nil, nil, &out)
	return out, err
}

// Exec runs cmd in a running container and waits for it, copying its output
// to stdout and stderr as it arrives. It returns the command's exit code. If
// stdout stops accepting output, the stream is closed and the write error is
// returned.
func (c *Client) Exec(ctx context.Context, containerID string, cmd, env []string, stdout, stderr io.Writer) (int, error) {
	create := map[string]any{
		"AttachStdout": true,
		"AttachStderr": true,
		"Cmd":          cmd,
		"Env":          env,
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(containerID)+"/exec", nil, create, &created); err != nil {
		return -1, fmt.Errorf("exec in %s: %w", short(containerID), err)
	}

	req, err := c.newRequest(ctx, http.MethodPost, "/exec/"+url.PathEscape(created.ID)+"/start", nil,
		map[string]bool{"Detach": false, "Tty": false})
	if err != nil {
		return -1, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return -1, fmt.Errorf("docker: %w", err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return -1, responseError(resp)
	}
	err = demux(resp.Body, stdout, stderr)
	resp.Body.Close()
	if err != nil {
		return -1, err
	}

	var inspect struct {
		Running  bool `json:"Running"`
		ExitCode int  `json:"ExitCode"`
	}
	if err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(created.ID)+"/json", nil, nil, &inspect); err != nil {
		return -1, err
	}
	if inspect.Running {
		return -1, errors.New("the command's output ended while it was still running")
	}
	return inspect.ExitCode, nil
}

// demux splits Docker's multiplexed stream: frames of an 8-byte header (the
// stream, three zero bytes, a big-endian length) and the payload.
func demux(r io.Reader, stdout, stderr io.Writer) error {
	br := bufio.NewReaderSize(r, 32<<10)
	var header [8]byte
	for {
		if _, err := io.ReadFull(br, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read exec output: %w", err)
		}
		size := int64(binary.BigEndian.Uint32(header[4:]))
		var dst io.Writer
		switch header[0] {
		case 1:
			dst = stdout
		case 2:
			dst = stderr
		default:
			dst = io.Discard
		}
		if dst == nil {
			dst = io.Discard
		}
		n, err := io.Copy(markWrites{dst}, io.LimitReader(br, size))
		if err != nil {
			var we *writeError
			if errors.As(err, &we) {
				return we.err
			}
			return fmt.Errorf("read exec output: %w", err)
		}
		if n < size {
			return fmt.Errorf("read exec output: %w", io.ErrUnexpectedEOF)
		}
	}
}

// writeError marks an error from the destination of a copy, as opposed to
// the stream it is read from.
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }

type markWrites struct{ w io.Writer }

func (m markWrites) Write(p []byte) (int, error) {
	n, err := m.w.Write(p)
	if err != nil {
		err = &writeError{err}
	}
	return n, err
}

// LoadImage loads an image tarball, as `docker load` does.
func (c *Client) LoadImage(ctx context.Context, tarball io.Reader) error {
	req, err := c.newRequest(ctx, http.MethodPost, "/images/load", url.Values{"quiet": {"1"}}, nil)
	if err != nil {
		return err
	}
	req.Body = io.NopCloser(tarball)
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	// As with pulls, an error part-way arrives in the stream.
	dec := json.NewDecoder(resp.Body)
	for {
		var msg struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&msg); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("load image: %w", err)
		}
		if msg.Error != "" {
			return fmt.Errorf("load image: %s", msg.Error)
		}
	}
}

// RemoveImage deletes an image, even if a stopped container uses it. A
// missing image is not an error.
func (c *Client) RemoveImage(ctx context.Context, ref string) error {
	q := url.Values{"force": {"1"}}
	err := c.do(ctx, http.MethodDelete, "/images/"+escapeRef(ref), q, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Volume is a Docker volume as ListVolumes returns it.
type Volume struct {
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
}

// ListVolumes lists the volumes that have every one of the given labels
// (key=value).
func (c *Client) ListVolumes(ctx context.Context, labels map[string]string) ([]Volume, error) {
	filter := map[string][]string{}
	for k, v := range labels {
		filter["label"] = append(filter["label"], k+"="+v)
	}
	raw, err := json.Marshal(filter)
	if err != nil {
		return nil, err
	}
	var out struct {
		Volumes []Volume `json:"Volumes"`
	}
	if err := c.do(ctx, http.MethodGet, "/volumes", url.Values{"filters": {string(raw)}}, nil, &out); err != nil {
		return nil, err
	}
	return out.Volumes, nil
}

// GetVolume returns a volume, or ErrNotFound.
func (c *Client) GetVolume(ctx context.Context, name string) (Volume, error) {
	var v Volume
	err := c.do(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, nil, &v)
	return v, err
}

// CreateVolume makes an empty volume. One that exists is left as it is.
func (c *Client) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	return c.do(ctx, http.MethodPost, "/volumes/create", nil, Volume{Name: name, Labels: labels}, nil)
}

// LabelKeeps is on a container that only holds on to the volume it names, so
// that another platform's clean-up does not take it for unused.
const LabelKeeps = "dokforge.keeps"

// ContainersWithVolume lists the containers that mount a volume, stopped ones
// too, but not one that only holds on to it.
func (c *Client) ContainersWithVolume(ctx context.Context, name string) ([]Container, error) {
	raw, err := json.Marshal(map[string][]string{"volume": {name}})
	if err != nil {
		return nil, err
	}
	var out []Container
	err = c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}, "filters": {string(raw)}}, nil, &out)
	return slices.DeleteFunc(out, func(c Container) bool { return c.Labels[LabelKeeps] != "" }), err
}

// ExtractTo unpacks a tar stream into dir in a container's file system,
// volumes mounted there included, keeping owners and modes. The container
// does not have to be running.
func (c *Client) ExtractTo(ctx context.Context, containerID, dir string, r io.Reader) error {
	return c.putArchive(ctx, containerID, url.Values{"path": {dir}}, io.NopCloser(r))
}

// RemoveVolume deletes a volume. A missing volume is not an error.
func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, nil)
	if errors.Is(err, ErrConflict) {
		raw, _ := json.Marshal(map[string][]string{"label": {LabelKeeps + "=" + name}})
		var held []Container
		if c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}, "filters": {string(raw)}}, nil, &held) == nil && len(held) > 0 {
			for _, h := range held {
				if rmErr := c.RemoveContainer(ctx, h.ID); rmErr != nil {
					return rmErr
				}
			}
			err = c.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, nil)
		}
	}
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// CopyFile writes a file into a container's file system at dir/name, from
// size bytes of r, readable by everyone. It does not have to be running.
func (c *Client) CopyFile(ctx context.Context, containerID, dir, name string, size int64, r io.Reader) error {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, ModTime: time.Now(), Typeflag: tar.TypeReg})
		if err == nil {
			_, err = io.CopyN(tw, r, size)
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	return c.putArchive(ctx, containerID, url.Values{"path": {dir}}, pr)
}

// writeFile writes a file into a container that has not started, readable by
// everyone, and makes the directories it is in that do not exist.
func (c *Client) writeFile(ctx context.Context, containerID string, f File) error {
	// The archive names only directories that are missing: an entry for one
	// that exists would change its owner and mode.
	dir := path.Dir(f.Path)
	var missing []string
	for dir != "/" {
		ok, err := c.PathExists(ctx, containerID, dir)
		if err != nil {
			return err
		}
		if ok {
			break
		}
		missing = append(missing, dir)
		dir = path.Dir(dir)
	}
	under := func(p string) string { return strings.TrimPrefix(strings.TrimPrefix(p, dir), "/") }
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	now := time.Now()
	for _, d := range slices.Backward(missing) {
		if err := tw.WriteHeader(&tar.Header{Name: under(d) + "/", Mode: 0o755, ModTime: now, Typeflag: tar.TypeDir}); err != nil {
			return err
		}
	}
	if err := tw.WriteHeader(&tar.Header{Name: under(f.Path), Mode: 0o644, Size: int64(len(f.Content)), ModTime: now, Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, f.Content); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return c.putArchive(ctx, containerID, url.Values{"path": {dir}, "noOverwriteDirNonDir": {"true"}}, io.NopCloser(&buf))
}

// PathExists reports whether a path exists in a container's file system.
func (c *Client) PathExists(ctx context.Context, containerID, p string) (bool, error) {
	u := c.base + "/containers/" + url.PathEscape(containerID) + "/archive?" + url.Values{"path": {p}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return false, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return false, nil
	case resp.StatusCode >= 300:
		return false, fmt.Errorf("docker: look for %s: %s", p, resp.Status)
	}
	return true, nil
}

// putArchive extracts a tar archive into a container's file system.
func (c *Client) putArchive(ctx context.Context, containerID string, query url.Values, body io.ReadCloser) error {
	u := c.base + "/containers/" + url.PathEscape(containerID) + "/archive?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, body)
	if err != nil {
		body.Close()
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	return nil
}

// ArchiveFrom returns a tar stream of path in a container's file system,
// whose entries start with path's last element. The container does not have
// to be running; volumes mounted under path are included. The caller closes
// it.
func (c *Client) ArchiveFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error) {
	u := c.base + "/containers/" + url.PathEscape(containerID) + "/archive?" + url.Values{"path": {path}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, responseError(resp)
	}
	return resp.Body, nil
}

// LogOptions choose the output Logs returns.
type LogOptions struct {
	// Tail is how many lines from the end.
	Tail int
	// Since, if set, leaves out lines from before it.
	Since time.Time
}

// Logs returns the last lines of a container's output, stdout and stderr
// together, each line starting with its time. It works on stopped
// containers too.
func (c *Client) Logs(ctx context.Context, containerID string, opts LogOptions) (string, error) {
	q := url.Values{
		"stdout":     {"1"},
		"stderr":     {"1"},
		"timestamps": {"1"},
		"tail":       {fmt.Sprint(opts.Tail)},
	}
	if !opts.Since.IsZero() {
		q.Set("since", fmt.Sprintf("%d.%09d", opts.Since.Unix(), opts.Since.Nanosecond()))
	}
	req, err := c.newRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(containerID)+"/logs", q, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", responseError(resp)
	}
	out := tailBuffer{max: maxLogBytes}
	if err := demux(resp.Body, &out, &out); err != nil {
		return "", fmt.Errorf("logs of %s: %w", short(containerID), err)
	}
	// Programs write any bytes they like, and the protocol takes only text.
	return strings.ToValidUTF8(out.String(), "\uFFFD"), nil
}

// maxLogBytes caps what Logs returns.
const maxLogBytes = 1 << 20

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if len(b.buf) > 2*b.max {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	return string(b.buf[max(len(b.buf)-b.max, 0):])
}

// maxFrame is the largest piece of output Follow reads at once; Docker's own
// are at most 16 KiB and their time.
const maxFrame = 1 << 20

// maxFollowLine is the longest line Follow puts together from the pieces
// Docker splits a long one into.
const maxFollowLine = 64 << 10

// FollowOptions choose the output Follow reads.
type FollowOptions struct {
	// Since, if set, leaves out lines from before it.
	Since time.Time
	// Tail, if above zero, reads only that many of the last lines.
	Tail int
	// Follow keeps reading until the container stops.
	Follow bool
}

// Follow calls fn with each line a container wrote, with the time Docker
// took it and whether it went to stderr. With opts.Follow it returns when
// the container stops or ctx ends.
func (c *Client) Follow(ctx context.Context, containerID string, opts FollowOptions, fn func(stderr bool, at time.Time, line string)) error {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}}
	if opts.Follow {
		q.Set("follow", "1")
	}
	if opts.Tail > 0 {
		q.Set("tail", fmt.Sprint(opts.Tail))
	}
	if !opts.Since.IsZero() {
		q.Set("since", fmt.Sprintf("%d.%09d", opts.Since.Unix(), opts.Since.Nanosecond()))
	}
	req, err := c.newRequest(ctx, http.MethodGet, "/containers/"+url.PathEscape(containerID)+"/logs", q, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	if err := readFrames(resp.Body, fn); err != nil {
		return fmt.Errorf("logs of %s: %w", short(containerID), err)
	}
	return nil
}

// readFrames reads Docker's multiplexed log stream with timestamps: each
// frame is a header, then a time and a piece of output. A piece that does
// not end a line goes on in the next of its stream.
func readFrames(r io.Reader, fn func(stderr bool, at time.Time, line string)) error {
	br := bufio.NewReaderSize(r, 32<<10)
	var header [8]byte
	var partial [2]struct {
		at   time.Time
		line []byte
		open bool
	}
	emit := func(i int) {
		if partial[i].open {
			fn(i == 1, partial[i].at, strings.TrimSuffix(string(partial[i].line), "\r"))
			partial[i].open, partial[i].line = false, partial[i].line[:0]
		}
	}
	defer func() {
		emit(0)
		emit(1)
	}()
	var payload []byte
	for {
		if _, err := io.ReadFull(br, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		size := int(binary.BigEndian.Uint32(header[4:]))
		if size > maxFrame {
			return fmt.Errorf("a frame of %d bytes", size)
		}
		if cap(payload) < size {
			payload = make([]byte, size)
		}
		payload = payload[:size]
		if _, err := io.ReadFull(br, payload); err != nil {
			return err
		}
		if header[0] != 1 && header[0] != 2 {
			continue
		}
		i := int(header[0]) - 1
		stamp, text, ok := bytes.Cut(payload, []byte(" "))
		if !ok {
			stamp, text = payload, nil
		}
		at, err := time.Parse(time.RFC3339Nano, string(bytes.TrimSuffix(stamp, []byte("\n"))))
		if err != nil {
			continue
		}
		p := &partial[i]
		if !p.open {
			p.at, p.open = at, true
		}
		line, ended := bytes.CutSuffix(text, []byte("\n"))
		p.line = append(p.line, line...)
		if ended || len(p.line) >= maxFollowLine {
			emit(i)
		}
	}
}
