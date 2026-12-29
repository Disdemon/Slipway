package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/workload"
)

// manifestTypes are the manifests BuildKit and Docker push.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// expired returns the tags of a repository to delete: all builds but the
// Keep newest, except those in keep. Tags that are not builds stay.
func expired(repo string, tags []string, keep map[string]bool) []string {
	type build struct {
		tag    string
		number int
	}
	var builds []build
	for _, t := range tags {
		if n, ok := buildNumber(t); ok {
			builds = append(builds, build{t, n})
		}
	}
	sort.Slice(builds, func(i, j int) bool { return builds[i].number > builds[j].number })
	var out []string
	for i, b := range builds {
		if i < Keep || keep[repo+":"+b.tag] {
			continue
		}
		out = append(out, b.tag)
	}
	sort.Strings(out)
	return out
}

// buildNumber reads the build number from a tag such as b12-0123456789ab.
func buildNumber(tag string) (int, bool) {
	rest, ok := strings.CutPrefix(tag, "b")
	if !ok {
		return 0, false
	}
	num, _, ok := strings.Cut(rest, "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(num)
	return n, err == nil && n > 0
}

// collect deletes the images past retention and frees their space. It runs
// only while no build pushes.
func (r *Registry) collect(ctx context.Context, address string, keepImages []string) error {
	keep := map[string]bool{}
	for _, img := range keepImages {
		if name, ok := strings.CutPrefix(img, workload.BuiltImageRegistry+"/"); ok {
			keep[name] = true
		}
	}
	c, err := r.client()
	if err != nil {
		return err
	}
	base := "https://" + address + "/v2/"
	repos, err := repositories(ctx, c, base)
	if err != nil {
		return err
	}
	deleted := 0
	for _, repo := range repos {
		var list struct {
			Tags []string `json:"tags"`
		}
		if err := getJSON(ctx, c, base+repo+"/tags/list", &list); err != nil {
			return err
		}
		for _, tag := range expired(repo, list.Tags, keep) {
			if err := deleteTag(ctx, c, base, repo, tag); err != nil {
				return fmt.Errorf("delete %s:%s: %w", repo, tag, err)
			}
			deleted++
		}
	}
	if deleted == 0 {
		return nil
	}
	containers, err := r.Docker.ListContainers(ctx, map[string]string{labelManaged: "true", LabelRegistry: r.NodeID, labelSide: "push"})
	if err != nil || len(containers) == 0 {
		return err
	}
	var out strings.Builder
	code, err := r.Docker.Exec(ctx, containers[0].ID,
		[]string{"registry", "garbage-collect", "--delete-untagged", "/etc/distribution/config.yml"}, nil, io.Discard, &out)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("garbage-collect exited with code %d: %s", code, strings.TrimSpace(out.String()))
	}
	r.Log.Info("old images deleted from the registry", "images", deleted)
	return nil
}

// catalogPage is how many repositories one catalog request asks for: the
// registry refuses more than 1000.
const catalogPage = 1000

// repositories lists the registry's repositories, a page at a time.
func repositories(ctx context.Context, c *http.Client, base string) ([]string, error) {
	var all []string
	last := ""
	for {
		u := base + "_catalog?n=" + strconv.Itoa(catalogPage)
		if last != "" {
			u += "&last=" + url.QueryEscape(last)
		}
		var page struct {
			Repositories []string `json:"repositories"`
		}
		if err := getJSON(ctx, c, u, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Repositories...)
		if len(page.Repositories) < catalogPage {
			return all, nil
		}
		last = page.Repositories[len(page.Repositories)-1]
	}
}

func getJSON(ctx context.Context, c *http.Client, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// deleteTag deletes the manifest a tag names, by its digest, as the
// registry requires.
func deleteTag(ctx context.Context, c *http.Client, base, repo, tag string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, base+repo+"/manifests/"+url.PathEscape(tag), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", strings.Join(manifestTypes, ", "))
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if resp.StatusCode != http.StatusOK || digest == "" {
		return fmt.Errorf("look up the digest: %s", resp.Status)
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodDelete, base+repo+"/manifests/"+digest, nil)
	if err != nil {
		return err
	}
	resp, err = c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("delete the manifest: %s", resp.Status)
	}
	return nil
}

// Remote is where an image Slipway built lives in the registry at address.
func Remote(address, image string) string {
	return address + "/" + strings.TrimPrefix(image, workload.BuiltImageRegistry+"/")
}

var _ Docker = (*docker.Client)(nil)
