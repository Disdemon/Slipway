package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Websites without a container. See docs/adr/0121-sites-without-a-container.md.

// withFound gives a website what the build of its image found. An image no
// build here made keeps what it had, which is from an earlier deploy of it.
func withFound(ctx context.Context, tx pgx.Tx, spec workload.Spec) (*workload.Site, error) {
	if spec.Site == nil {
		return nil, nil
	}
	site := *spec.Site
	var raw []byte
	err := tx.QueryRow(ctx, "SELECT site FROM builds WHERE image = $1 ORDER BY created_at DESC LIMIT 1", spec.Image).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &site, nil
	case err != nil:
		return nil, err
	}
	site.Found = nil
	if raw != nil {
		if err := json.Unmarshal(raw, &site.Found); err != nil {
			return nil, fmt.Errorf("the website build %s found: %w", spec.Image, err)
		}
	}
	return &site, nil
}

// canBeSite refuses a service that needs something running.
func canBeSite(svc Service) error {
	switch {
	case svc.Database != nil:
		return errors.New("a database needs its container")
	case svc.Autoscale != nil:
		return fmt.Errorf("%s scales automatically, and a website without a container uses nothing to scale by; turn that off first", svc.Label())
	}
	return nil
}

// siteLabel says which folder a website is served from, and the page an
// unknown address shows, or "" for an app in a container.
func siteLabel(s workload.Spec) string {
	if s.Site == nil {
		return ""
	}
	r := s.Site.Resolved()
	files, unknown := "files from "+r.Folder, "index.html"
	if r.Folder == "" {
		files = "files from a folder not known yet"
	}
	if r.Fallback == workload.SiteNotFound {
		unknown = "404.html"
	}
	return files + ", unknown addresses show " + unknown
}
