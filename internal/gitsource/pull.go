package gitsource

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Pull and merge requests that DokForge opens, each with one commit on a
// branch of its own. See docs/adr/0118-code-fixes.md.

// PullFile is a file as the pull request leaves it.
type PullFile struct {
	Path, Content string
	// Created says the file is new.
	Created    bool
	Executable bool
}

// NewPull is a pull request to open.
type NewPull struct {
	// Base is the branch it asks to change, and Commit the commit of that
	// branch the files were read at.
	Base, Commit string
	// Head is the new branch.
	Head        string
	Title, Body string
	Files       []PullFile
}

// Pull is a pull or merge request.
type Pull struct {
	Number int
	URL    string
}

// ErrNoWriteAccess means the token may read the repository but not write.
var ErrNoWriteAccess = errors.New("DokForge may read this repository but not write to it")

// ErrMerged means a pull request is merged, so it cannot be closed.
var ErrMerged = errors.New("the pull request is merged already")

// OpenPull pushes a branch with one commit to owner/repo, and opens a pull
// request from it.
func (c *StatusClient) OpenPull(ctx context.Context, token, owner, repo string, p NewPull) (Pull, error) {
	base := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := c.call(ctx, http.MethodGet, base+"/git/commits/"+url.PathEscape(p.Commit), token, nil, &parent); err != nil {
		return Pull{}, err
	}
	type entry struct {
		Path    string `json:"path"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	entries := make([]entry, len(p.Files))
	for i, f := range p.Files {
		entries[i] = entry{Path: f.Path, Mode: "100644", Type: "blob", Content: f.Content}
		if f.Executable {
			entries[i].Mode = "100755"
		}
	}
	var tree, commit struct {
		SHA string `json:"sha"`
	}
	if err := c.call(ctx, http.MethodPost, base+"/git/trees", token, map[string]any{"base_tree": parent.Tree.SHA, "tree": entries}, &tree); err != nil {
		return Pull{}, mayNotWrite(err)
	}
	if err := c.call(ctx, http.MethodPost, base+"/git/commits", token,
		map[string]any{"message": p.Title, "tree": tree.SHA, "parents": []string{p.Commit}}, &commit); err != nil {
		return Pull{}, mayNotWrite(err)
	}
	if err := c.call(ctx, http.MethodPost, base+"/git/refs", token, map[string]string{"ref": "refs/heads/" + p.Head, "sha": commit.SHA}, nil); err != nil {
		return Pull{}, mayNotWrite(err)
	}
	var out struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := c.call(ctx, http.MethodPost, base+"/pulls", token,
		map[string]string{"title": p.Title, "head": p.Head, "base": p.Base, "body": p.Body}, &out); err != nil {
		c.dropBranch(ctx, token, base, p.Head)
		return Pull{}, mayNotWrite(err)
	}
	return Pull(out), nil
}

// ClosePull closes a pull request of owner/repo and deletes its branch.
func (c *StatusClient) ClosePull(ctx context.Context, token, owner, repo string, number int, head string) error {
	base := fmt.Sprintf("/repos/%s/%s", url.PathEscape(owner), url.PathEscape(repo))
	var now struct {
		Merged bool `json:"merged"`
	}
	path := fmt.Sprintf("%s/pulls/%d", base, number)
	if err := c.call(ctx, http.MethodGet, path, token, nil, &now); err != nil {
		return err
	}
	if now.Merged {
		return ErrMerged
	}
	if err := c.call(ctx, http.MethodPatch, path, token, map[string]string{"state": "closed"}, nil); err != nil {
		return mayNotWrite(err)
	}
	c.dropBranch(ctx, token, base, head)
	return nil
}

// dropBranch deletes a branch DokForge made. One that stays harms nothing.
func (c *StatusClient) dropBranch(ctx context.Context, token, base, head string) {
	_ = c.call(ctx, http.MethodDelete, base+"/git/refs/heads/"+escapePath(head), token, nil, nil)
}

// mayNotWrite tells a host's refusal of a token without the right to write
// from its other errors.
func mayNotWrite(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errGone) || strings.Contains(err.Error(), "answered 403") {
		said, _, _ := strings.Cut(err.Error(), ": ")
		return fmt.Errorf("%w (%s)", ErrNoWriteAccess, said)
	}
	return err
}

// OpenPull pushes a branch with one commit, and opens a merge or pull
// request from it.
func (f *Forge) OpenPull(ctx context.Context, repo string, p NewPull) (Pull, error) {
	var err error
	switch f.Provider {
	case GitLab:
		actions := make([]map[string]any, 0, len(p.Files))
		for _, file := range p.Files {
			action := "update"
			if file.Created {
				action = "create"
			}
			actions = append(actions, map[string]any{"action": action, "file_path": file.Path, "content": file.Content})
		}
		err = f.call(ctx, http.MethodPost, f.project(repo)+"/repository/commits",
			map[string]any{"branch": p.Head, "start_sha": p.Commit, "commit_message": p.Title, "actions": actions}, nil)
	case Gitea:
		err = f.commitGitea(ctx, repo, p)
	default:
		err = f.commitBitbucket(ctx, repo, p)
	}
	if err != nil {
		return Pull{}, mayNotWrite(err)
	}
	out, err := f.openPull(ctx, repo, p)
	if err != nil {
		f.dropBranch(ctx, repo, p.Head)
		return Pull{}, mayNotWrite(err)
	}
	return out, nil
}

// commitGitea commits on top of the branch as it is now. Naming each file's
// hash has Gitea refuse when one changed since DokForge read it.
func (f *Forge) commitGitea(ctx context.Context, repo string, p NewPull) error {
	files := make([]map[string]string, 0, len(p.Files))
	for _, file := range p.Files {
		entry := map[string]string{"operation": "create", "path": file.Path, "content": base64.StdEncoding.EncodeToString([]byte(file.Content))}
		if !file.Created {
			var at struct {
				SHA string `json:"sha"`
			}
			if err := f.call(ctx, http.MethodGet, f.project(repo)+"/contents/"+escapePath(file.Path)+"?ref="+url.QueryEscape(p.Commit), nil, &at); err != nil {
				return err
			}
			entry["operation"], entry["sha"] = "update", at.SHA
		}
		files = append(files, entry)
	}
	return f.call(ctx, http.MethodPost, f.project(repo)+"/contents",
		map[string]any{"branch": p.Base, "new_branch": p.Head, "message": p.Title, "files": files}, nil)
}

// commitBitbucket commits with the one endpoint of Bitbucket that takes a
// form.
func (f *Forge) commitBitbucket(ctx context.Context, repo string, p NewPull) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, kv := range [][2]string{{"message", p.Title}, {"branch", p.Head}, {"parents", p.Commit}} {
		if err := form.WriteField(kv[0], kv[1]); err != nil {
			return err
		}
	}
	for _, file := range p.Files {
		// The leading slash keeps a file named message apart from the field.
		w, err := form.CreateFormFile("/"+file.Path, file.Path[strings.LastIndex(file.Path, "/")+1:])
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, file.Content); err != nil {
			return err
		}
	}
	if err := form.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.api()+f.project(repo)+"/src", &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+f.Token)
	req.Header.Set("User-Agent", "dokforge")
	hc := f.HTTP
	if hc == nil {
		hc = DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("%s answered %s: %s", f.Name(), resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (f *Forge) openPull(ctx context.Context, repo string, p NewPull) (Pull, error) {
	path := f.project(repo)
	switch f.Provider {
	case GitLab:
		var out struct {
			Number int    `json:"iid"`
			URL    string `json:"web_url"`
		}
		err := f.call(ctx, http.MethodPost, path+"/merge_requests", map[string]any{"source_branch": p.Head, "target_branch": p.Base,
			"title": p.Title, "description": p.Body, "remove_source_branch": true}, &out)
		return Pull(out), err
	case Gitea:
		var out struct {
			Number int    `json:"number"`
			URL    string `json:"html_url"`
		}
		err := f.call(ctx, http.MethodPost, path+"/pulls", map[string]string{"head": p.Head, "base": p.Base, "title": p.Title, "body": p.Body}, &out)
		return Pull(out), err
	}
	branch := func(name string) map[string]any { return map[string]any{"branch": map[string]string{"name": name}} }
	var out struct {
		ID    int `json:"id"`
		Links struct {
			HTML struct {
				Href string `json:"href"`
			} `json:"html"`
		} `json:"links"`
	}
	err := f.call(ctx, http.MethodPost, path+"/pullrequests", map[string]any{"title": p.Title, "description": p.Body,
		"source": branch(p.Head), "destination": branch(p.Base), "close_source_branch": true}, &out)
	return Pull{Number: out.ID, URL: out.Links.HTML.Href}, err
}

// ClosePull closes a merge or pull request and deletes its branch.
func (f *Forge) ClosePull(ctx context.Context, repo string, number int, head string) error {
	kind := map[string]string{GitLab: "merge_requests", Gitea: "pulls", Bitbucket: "pullrequests"}[f.Provider]
	path := f.project(repo) + "/" + kind + "/" + strconv.Itoa(number)
	var now struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if err := f.call(ctx, http.MethodGet, path, nil, &now); err != nil {
		return err
	}
	if now.Merged || strings.EqualFold(now.State, "merged") {
		return ErrMerged
	}
	var err error
	switch f.Provider {
	case GitLab:
		err = f.call(ctx, http.MethodPut, path, map[string]string{"state_event": "close"}, nil)
	case Gitea:
		err = f.call(ctx, http.MethodPatch, path, map[string]string{"state": "closed"}, nil)
	default:
		err = f.call(ctx, http.MethodPost, path+"/decline", nil, nil)
	}
	if err != nil {
		return mayNotWrite(err)
	}
	f.dropBranch(ctx, repo, head)
	return nil
}

func (f *Forge) dropBranch(ctx context.Context, repo, head string) {
	path := f.project(repo)
	switch f.Provider {
	case GitLab:
		path += "/repository/branches/" + url.PathEscape(head)
	case Gitea:
		path += "/branches/" + escapePath(head)
	default:
		path += "/refs/branches/" + escapePath(head)
	}
	_ = f.call(ctx, http.MethodDelete, path, nil, nil)
}
