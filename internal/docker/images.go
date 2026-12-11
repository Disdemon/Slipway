package docker

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
