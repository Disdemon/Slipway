package gitsource

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "acme-shop-1111/", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "acme-shop-1111/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"})
	for name, text := range files {
		mode := int64(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: "acme-shop-1111/" + name, Typeflag: tar.TypeReg, Size: int64(len(text)), Mode: mode}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(text))
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// host records the requests of a git host and answers with the given
// bodies, by "METHOD /path".
type host struct {
	t       *testing.T
	answers map[string]string
	refuse  string // a "METHOD /path" answered with 403
	calls   []string
	bodies  map[string]string
}

func (h *host) serve() *httptest.Server {
	h.bodies = map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.EscapedPath()
		h.calls = append(h.calls, key)
		if r.Header.Get("Authorization") == "" && r.Header.Get("PRIVATE-TOKEN") == "" {
			h.t.Errorf("%s without a token", key)
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				h.t.Error(err)
			}
			got := fmt.Sprint(r.MultipartForm.Value["message"], r.MultipartForm.Value["branch"], r.MultipartForm.Value["parents"])
			for name, f := range r.MultipartForm.File {
				o, _ := f[0].Open()
				b, _ := io.ReadAll(o)
				got += " " + name + "=" + string(b)
			}
			h.bodies[key] = got
		} else {
			b, _ := io.ReadAll(r.Body)
			h.bodies[key] = string(b)
		}
		if key == h.refuse {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		if a, ok := h.answers[key]; ok {
			_, _ = io.WriteString(w, a)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.t.Errorf("unexpected %s", key)
		http.NotFound(w, r)
	}))
	h.t.Cleanup(srv.Close)
	return srv
}

var change = NewPull{Base: "main", Commit: "1111", Head: "dokforge/fix-3-ab", Title: "Smaller batches", Body: "Why",
	Files: []PullFile{{Path: "src/run.sh", Content: "echo 50\n", Executable: true}, {Path: "new.txt", Content: "hi\n", Created: true}}}

func TestSnapshot(t *testing.T) {
	body := string(archive(t, map[string]string{"src/run.sh": "echo 5000\n", "logo.png": "\x89PNG\x00", "big.txt": strings.Repeat("a", MaxTextFile+1)}))
	check := func(name string, files map[string]SnapshotFile, err error) {
		t.Helper()
		if err != nil || len(files) != 3 || files["src/run.sh"].Text != "echo 5000\n" || !files["src/run.sh"].Executable ||
			files["logo.png"].Unread != "binary" || files["big.txt"].Unread != "too large" || files["big.txt"].Text != "" {
			t.Errorf("%s: %d files, %v", name, len(files), err)
		}
	}
	ctx := context.Background()
	h := &host{t: t, answers: map[string]string{
		"GET /repos/acme/shop/tarball/1111":                   body,
		"GET /projects/acme%2Fshop/repository/archive.tar.gz": body,
		"GET /repos/acme/shop/archive/1111.tar.gz":            body,
		"GET /acme/shop/get/1111.tar.gz":                      body,
		"GET /repos/acme/page/tarball/1111":                   "<html>",
	}}
	url := h.serve().URL
	c := &StatusClient{API: url}
	files, err := c.Snapshot(ctx, "t", "acme", "shop", "1111")
	check("GitHub", files, err)
	for _, p := range []string{GitLab, Gitea, Bitbucket} {
		files, err := (&Forge{Provider: p, Base: url, API: url, Token: "t"}).Snapshot(ctx, "acme/shop", "1111")
		check(p, files, err)
	}
	if _, err := c.Snapshot(ctx, "t", "acme", "page", "1111"); err == nil {
		t.Error("a page was read as an archive")
	}
}

func TestOpenPullGitHub(t *testing.T) {
	ctx := context.Background()
	const at = "/repos/acme/shop"
	h := &host{t: t, answers: map[string]string{
		"GET " + at + "/git/commits/1111": `{"tree":{"sha":"tree1"}}`,
		"POST " + at + "/git/trees":       `{"sha":"tree2"}`,
		"POST " + at + "/git/commits":     `{"sha":"2222"}`,
		"POST " + at + "/git/refs":        `{}`,
		"POST " + at + "/pulls":           `{"number":12,"html_url":"https://github.com/acme/shop/pull/12"}`,
		"GET " + at + "/pulls/12":         `{"merged":false}`,
		"PATCH " + at + "/pulls/12":       `{}`,
		"GET " + at + "/pulls/13":         `{"merged":true}`,
	}}
	c := &StatusClient{API: h.serve().URL}
	p, err := c.OpenPull(ctx, "t", "acme", "shop", change)
	if err != nil || p.Number != 12 || p.URL != "https://github.com/acme/shop/pull/12" {
		t.Fatalf("%+v %v", p, err)
	}
	var tree struct {
		Base string `json:"base_tree"`
		Tree []struct{ Path, Mode, Content string }
	}
	_ = json.Unmarshal([]byte(h.bodies["POST "+at+"/git/trees"]), &tree)
	if tree.Base != "tree1" || len(tree.Tree) != 2 || tree.Tree[0].Mode != "100755" || tree.Tree[1].Mode != "100644" || tree.Tree[0].Content != "echo 50\n" {
		t.Errorf("tree %+v", tree)
	}
	if b := h.bodies["POST "+at+"/git/commits"]; !strings.Contains(b, `"parents":["1111"]`) {
		t.Errorf("commit %s", b)
	}
	if b := h.bodies["POST "+at+"/git/refs"]; !strings.Contains(b, `"refs/heads/dokforge/fix-3-ab"`) || !strings.Contains(b, `"2222"`) {
		t.Errorf("ref %s", b)
	}
	if err := c.ClosePull(ctx, "t", "acme", "shop", 12, change.Head); err != nil || !slices.Contains(h.calls, "DELETE "+at+"/git/refs/heads/dokforge/fix-3-ab") {
		t.Fatalf("close: %v %v", err, h.calls)
	}
	if err := c.ClosePull(ctx, "t", "acme", "shop", 13, change.Head); !errors.Is(err, ErrMerged) {
		t.Fatalf("close a merged one: %v", err)
	}
	// Without the right to write, and when only the pull request is refused.
	h.refuse, h.calls = "POST "+at+"/git/trees", nil
	if _, err := c.OpenPull(ctx, "t", "acme", "shop", change); !errors.Is(err, ErrNoWriteAccess) || strings.Contains(err.Error(), "{") {
		t.Fatalf("no access: %v", err)
	}
	h.refuse, h.calls = "POST "+at+"/pulls", nil
	if _, err := c.OpenPull(ctx, "t", "acme", "shop", change); err == nil || h.calls[len(h.calls)-1] != "DELETE "+at+"/git/refs/heads/dokforge/fix-3-ab" {
		t.Fatalf("the branch stayed: %v %v", err, h.calls)
	}
}

func TestOpenPullForges(t *testing.T) {
	ctx := context.Background()
	b64 := base64.StdEncoding.EncodeToString([]byte("echo 50\n"))
	for _, c := range []struct {
		provider       string
		answers        map[string]string
		commit         string   // where the commit goes
		has            []string // in its body
		closing, clean string
		merged         string // the request's address and a merged answer
	}{
		{GitLab, map[string]string{
			"POST /projects/acme%2Fshop/repository/commits": `{}`,
			"POST /projects/acme%2Fshop/merge_requests":     `{"iid":12,"web_url":"https://git/12"}`,
			"GET /projects/acme%2Fshop/merge_requests/12":   `{"state":"opened"}`,
			"PUT /projects/acme%2Fshop/merge_requests/12":   `{}`,
		}, "POST /projects/acme%2Fshop/repository/commits", []string{`"start_sha":"1111"`, `"action":"update"`, `"action":"create"`, `"branch":"dokforge/fix-3-ab"`},
			"PUT /projects/acme%2Fshop/merge_requests/12", "DELETE /projects/acme%2Fshop/repository/branches/dokforge%2Ffix-3-ab", `{"state":"merged"}`},
		{Gitea, map[string]string{
			"GET /repos/acme/shop/contents/src/run.sh": `{"sha":"blob1"}`,
			"POST /repos/acme/shop/contents":           `{}`,
			"POST /repos/acme/shop/pulls":              `{"number":12,"html_url":"https://git/12"}`,
			"GET /repos/acme/shop/pulls/12":            `{"state":"open","merged":false}`,
			"PATCH /repos/acme/shop/pulls/12":          `{}`,
		}, "POST /repos/acme/shop/contents", []string{`"new_branch":"dokforge/fix-3-ab"`, `"sha":"blob1"`, b64, `"operation":"create"`},
			"PATCH /repos/acme/shop/pulls/12", "DELETE /repos/acme/shop/branches/dokforge/fix-3-ab", `{"state":"closed","merged":true}`},
		{Bitbucket, map[string]string{
			"POST /repositories/acme/shop/src":                     ``,
			"POST /repositories/acme/shop/pullrequests":            `{"id":12,"links":{"html":{"href":"https://git/12"}}}`,
			"GET /repositories/acme/shop/pullrequests/12":          `{"state":"OPEN"}`,
			"POST /repositories/acme/shop/pullrequests/12/decline": `{}`,
		}, "POST /repositories/acme/shop/src", []string{"[dokforge/fix-3-ab]", "[1111]", "/src/run.sh=echo 50", "/new.txt=hi"},
			"POST /repositories/acme/shop/pullrequests/12/decline", "DELETE /repositories/acme/shop/refs/branches/dokforge/fix-3-ab", `{"state":"MERGED"}`},
	} {
		t.Run(c.provider, func(t *testing.T) {
			h := &host{t: t, answers: c.answers}
			f := &Forge{Provider: c.provider, API: h.serve().URL, Token: "t"}
			p, err := f.OpenPull(ctx, "acme/shop", change)
			if err != nil || p.Number != 12 || p.URL != "https://git/12" {
				t.Fatalf("%+v %v", p, err)
			}
			for _, s := range c.has {
				if !strings.Contains(h.bodies[c.commit], s) {
					t.Errorf("%s is not in %s", s, h.bodies[c.commit])
				}
			}
			if err := f.ClosePull(ctx, "acme/shop", 12, change.Head); err != nil || !slices.Contains(h.calls, c.closing) || h.calls[len(h.calls)-1] != c.clean {
				t.Fatalf("close: %v %v", err, h.calls)
			}
			for k := range c.answers {
				if strings.HasPrefix(k, "GET ") && strings.HasSuffix(k, "/12") {
					c.answers[k] = c.merged
				}
			}
			if err := f.ClosePull(ctx, "acme/shop", 12, change.Head); !errors.Is(err, ErrMerged) {
				t.Fatalf("close a merged one: %v", err)
			}
			h.refuse = c.commit
			if _, err := f.OpenPull(ctx, "acme/shop", change); !errors.Is(err, ErrNoWriteAccess) {
				t.Fatalf("no access: %v", err)
			}
		})
	}
}
