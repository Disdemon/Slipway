package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// TagImage gives the image source another name, target, as repository:tag.
func (c *Client) TagImage(ctx context.Context, source, target string) error {
	repo, tag := SplitTag(target)
	return c.do(ctx, http.MethodPost, "/images/"+escapeRef(source)+"/tag", url.Values{"repo": {repo}, "tag": {tag}}, nil, nil)
}

// CommitContainer makes target, repository:tag, of a container's files: an
// image that starts entrypoint with cmd, whatever the container ran.
func (c *Client) CommitContainer(ctx context.Context, containerID, target string, entrypoint, cmd []string) error {
	repo, tag := SplitTag(target)
	body := struct {
		Entrypoint []string
		Cmd        []string
	}{entrypoint, cmd}
	err := c.do(ctx, http.MethodPost, "/commit", url.Values{"container": {containerID}, "repo": {repo}, "tag": {tag}}, body, nil)
	if err != nil {
		return fmt.Errorf("make image %s: %w", target, err)
	}
	return nil
}

// PushImage pushes ref, repository:tag, to its registry. Docker finds the
// registry's TLS files in /etc/docker/certs.d.
func (c *Client) PushImage(ctx context.Context, ref string) error {
	repo, tag := SplitTag(ref)
	req, err := c.newRequest(ctx, http.MethodPost, "/images/"+escapeRef(repo)+"/push", url.Values{"tag": {tag}}, nil)
	if err != nil {
		return err
	}
	// Docker wants credentials even when the registry takes certificates.
	req.Header.Set("X-Registry-Auth", base64.URLEncoding.EncodeToString([]byte("{}")))
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	return progressError(resp.Body, "push "+ref)
}

// progressError reads a pull or push progress stream to its end and returns
// the error in it, if any: errors part-way arrive with a 200 status.
func progressError(body io.Reader, what string) error {
	dec := json.NewDecoder(body)
	for {
		var msg struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&msg); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if msg.Error != "" {
			return fmt.Errorf("%s: %s", what, msg.Error)
		}
	}
}

// SplitTag splits repository:tag; a reference without a tag gets latest. A
// colon in the registry's host:port is not a tag.
func SplitTag(ref string) (repo, tag string) {
	slash := strings.LastIndex(ref, "/")
	if i := strings.LastIndex(ref, ":"); i > slash {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}

// Image is an image as ListImages returns it.
type Image struct {
	ID          string   `json:"Id"`
	RepoTags    []string `json:"RepoTags"`
	RepoDigests []string `json:"RepoDigests"`
	// Created is when the image was built, in Unix seconds.
	Created int64 `json:"Created"`
	Size    int64 `json:"Size"`
	// SharedSize is the part of Size other images share; -1 if unknown.
	SharedSize int64 `json:"SharedSize"`
}

// ListImages lists the node's images, with the space each shares with
// others.
func (c *Client) ListImages(ctx context.Context) ([]Image, error) {
	var out []Image
	if err := c.do(ctx, http.MethodGet, "/images/json", url.Values{"shared-size": {"1"}}, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ImageEntrypoint returns the entrypoint of a local image, or nil if it has
// none.
func (c *Client) ImageEntrypoint(ctx context.Context, ref string) ([]string, error) {
	var out struct {
		Config struct {
			Entrypoint []string `json:"Entrypoint"`
		} `json:"Config"`
	}
	if err := c.do(ctx, http.MethodGet, "/images/"+escapeRef(ref)+"/json", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Config.Entrypoint, nil
}

// ImageWorkdir returns the working directory of a local image, or "" for the
// root.
func (c *Client) ImageWorkdir(ctx context.Context, ref string) (string, error) {
	var out struct {
		Config struct {
			WorkingDir string `json:"WorkingDir"`
		} `json:"Config"`
	}
	err := c.do(ctx, http.MethodGet, "/images/"+escapeRef(ref)+"/json", nil, nil, &out)
	return out.Config.WorkingDir, err
}

// ImageEnv returns the variables a local image sets, as NAME=value.
func (c *Client) ImageEnv(ctx context.Context, ref string) ([]string, error) {
	var out struct {
		Config struct {
			Env []string `json:"Env"`
		} `json:"Config"`
	}
	err := c.do(ctx, http.MethodGet, "/images/"+escapeRef(ref)+"/json", nil, nil, &out)
	return out.Config.Env, err
}

// ImageID returns Docker's ID of a local image, and its size in bytes.
func (c *Client) ImageID(ctx context.Context, ref string) (id string, size int64, err error) {
	var out struct {
		ID   string `json:"Id"`
		Size int64  `json:"Size"`
	}
	err = c.do(ctx, http.MethodGet, "/images/"+escapeRef(ref)+"/json", nil, nil, &out)
	return out.ID, out.Size, err
}

// SaveImage writes a local image to w as docker save does.
func (c *Client) SaveImage(ctx context.Context, ref string, w io.Writer) error {
	req, err := c.newRequest(ctx, http.MethodGet, "/images/"+escapeRef(ref)+"/get", nil, nil)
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
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("save %s: %w", ref, err)
	}
	return nil
}

// ListAllContainers lists every container on the node, running or not,
// DokForge's or not.
func (c *Client) ListAllContainers(ctx context.Context) ([]Container, error) {
	var out []Container
	if err := c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}}, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteImage removes the name ref from its image, and deletes the image if
// no other name is left. Unlike RemoveImage it never forces: Docker refuses,
// with ErrConflict, while any container uses the image. It returns the IDs
// of the images deleted; a missing ref is not an error.
func (c *Client) DeleteImage(ctx context.Context, ref string) ([]string, error) {
	var out []struct {
		Deleted string `json:"Deleted"`
	}
	err := c.do(ctx, http.MethodDelete, "/images/"+escapeRef(ref), nil, nil, &out)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, d := range out {
		if d.Deleted != "" {
			ids = append(ids, d.Deleted)
		}
	}
	return ids, nil
}
