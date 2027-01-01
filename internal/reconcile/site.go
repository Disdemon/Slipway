package reconcile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/sites"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Websites without a container: a version's image is made into a container
// that never starts, to copy the website's folder out of it, and the edge
// proxy serves that. See docs/adr/0121-sites-without-a-container.md.

// SitesDir is the name, in the proxy's directory, of the websites' own.
const SitesDir = "sites"

// siteRuntime is what unpacking a website needs of Docker. *docker.Client
// implements it.
type siteRuntime interface {
	ImageWorkdir(ctx context.Context, ref string) (string, error)
	ArchiveFrom(ctx context.Context, containerID, path string) (io.ReadCloser, error)
}

var _ siteRuntime = (*docker.Client)(nil)

// Site returns the website the proxy serves for a workload, unless a
// container does.
func (w *Workloads) Site(name string) (proxy.Site, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.sites[name]
	if !ok || w.serving[name] != "" {
		return proxy.Site{}, false
	}
	return proxy.Site{Dir: proxyMount + "/" + SitesDir + "/" + name, Fallback: s.Fallback, Assets: s.Assets}, true
}

func (w *Workloads) setSite(name string, s sites.Site) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sites == nil {
		w.sites = map[string]sites.Site{}
	}
	w.sites[name] = s
}

func (w *Workloads) siteOf(name string) (sites.Site, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.sites[name]
	return s, ok
}

// findSites notes which website each workload has, before anything changes.
func (w *Workloads) findSites(specs []workload.Spec) {
	if w.Sites == nil {
		return
	}
	for _, spec := range specs {
		s, ok := w.Sites.Current(spec.Name)
		if !ok {
			continue
		}
		w.setSite(spec.Name, s)
		if spec.Site != nil && s.Version == spec.Hash() {
			// A container beside it is one the agent had no time to remove.
			w.setServing(spec.Name, "")
		}
	}
}

// tidySites deletes the websites of workloads that are gone, or that a
// container serves again.
func (w *Workloads) tidySites(specs []workload.Spec) error {
	if w.Sites == nil {
		return nil
	}
	names, err := w.Sites.Workloads()
	if err != nil {
		return fmt.Errorf("list websites: %w", err)
	}
	wanted := map[string]bool{}
	for _, spec := range specs {
		wanted[spec.Name] = spec.Site != nil || w.Serving(spec.Name) == ""
	}
	var errs []error
	for _, name := range names {
		if wanted[name] {
			continue
		}
		w.mu.Lock()
		delete(w.sites, name)
		w.mu.Unlock()
		if err := w.Sites.Remove(name); err != nil {
			errs = append(errs, fmt.Errorf("remove website %s: %w", name, err))
			continue
		}
		w.Log.Info("website removed", "workload", name)
	}
	return errors.Join(errs...)
}

// rolloutSite has the proxy serve a version of a website, and removes the
// containers that served the workload before.
func (w *Workloads) rolloutSite(ctx context.Context, spec workload.Spec, hash string, old []docker.Container) error {
	if w.Sites == nil {
		return errors.New("this server's agent keeps no websites")
	}
	if !w.Sites.Has(spec.Name, hash) {
		if err := w.unpackSite(ctx, spec, hash, old); err != nil {
			return err
		}
	}
	before, had := w.siteOf(spec.Name)
	had = had && w.Serving(spec.Name) == ""
	if err := w.Sites.Use(spec.Name, hash); err != nil {
		return fmt.Errorf("serve the website: %w", err)
	}
	now, ok := w.Sites.Current(spec.Name)
	if !ok || now.Version != hash {
		return errors.New("serve the website: the new version is not there")
	}
	w.setSite(spec.Name, now)
	w.setServing(spec.Name, "")
	// The proxy finds the new files by itself where it served the old ones.
	if w.OnSwitch != nil && !(had && before.SameRoute(now)) {
		if err := w.OnSwitch(ctx); err != nil {
			w.Log.Warn("moving traffic to the website", "workload", spec.Name, "err", err)
		}
	}
	w.Log.Info("website served", "workload", spec.Name, "image", spec.Image)
	return nil
}

// filesContainer names the container a website's files are copied from.
func filesContainer(workload string) string { return "dokforge-" + workload + "-files" }

// unpackSite copies a website's folder out of its image.
func (w *Workloads) unpackSite(ctx context.Context, spec workload.Spec, hash string, old []docker.Container) error {
	rt, ok := w.Runtime.(siteRuntime)
	if !ok {
		return errors.New("the container runtime cannot read an image's files")
	}
	site := spec.Site.Resolved()
	if site.Folder == "" {
		return errors.New("the build did not say which folder is the website. Name it under Settings → Website, or run the app in a container")
	}
	image := workload.NormalizeImage(spec.Image)
	if err := w.ensureImage(ctx, spec.Name, image); err != nil {
		if workload.IsBuiltImage(image) {
			return err
		}
		return fmt.Errorf("pull %s: %w", image, err)
	}
	folder := site.Folder
	if !path.IsAbs(folder) {
		dir, err := rt.ImageWorkdir(ctx, image)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", image, err)
		}
		folder = path.Join("/", dir, folder)
	}

	name := filesContainer(spec.Name)
	for _, c := range old {
		if c.Name() == name { // the agent stopped while it copied
			if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
				return fmt.Errorf("remove container %s: %w", short(c.ID), err)
			}
		}
	}
	id, err := w.Runtime.CreateContainer(ctx, name, docker.ContainerConfig{
		Image: image,
		// It never starts, but Docker wants a command, which an image of
		// files alone has not.
		Entrypoint: []string{"/none"},
		Labels:     map[string]string{LabelManaged: "true", LabelNode: w.NodeID, LabelWorkload: spec.Name},
		HostConfig: docker.HostConfig{NetworkMode: "none"},
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := w.Runtime.RemoveContainer(context.WithoutCancel(ctx), id); err != nil {
			w.Log.Warn("remove the container a website was copied from", "workload", spec.Name, "container", short(id), "err", err)
		}
	}()

	version := sites.Site{Version: hash, Fallback: site.Fallback, Assets: site.Assets}
	for range 5 { // links to links
		var got sites.Unpacked
		got, err = w.copySite(ctx, rt, spec.Name, version, id, folder)
		var link *sites.LinkError
		if !errors.As(err, &link) {
			if err == nil {
				w.Log.Info("website unpacked", "workload", spec.Name, "folder", folder, "files", got.Files, "bytes", got.Bytes,
					"unchanged", got.Kept, "left_out", got.LeftOut)
			}
			return err
		}
		if folder = path.Join(path.Dir(folder), link.Target); path.IsAbs(link.Target) {
			folder = path.Clean(link.Target)
		}
		if folder == "/" {
			break
		}
	}
	return fmt.Errorf("the folder %s is a link that leads nowhere", site.Folder)
}

func (w *Workloads) copySite(ctx context.Context, rt siteRuntime, name string, version sites.Site, id, folder string) (sites.Unpacked, error) {
	rc, err := rt.ArchiveFrom(ctx, id, folder)
	if errors.Is(err, docker.ErrNotFound) {
		return sites.Unpacked{}, fmt.Errorf("the app has no folder %s. Correct it under Settings → Website, or run the app in a container", folder)
	}
	if err != nil {
		return sites.Unpacked{}, fmt.Errorf("read %s: %w", folder, err)
	}
	defer rc.Close()
	return w.Sites.Unpack(ctx, name, version, folder, rc)
}
