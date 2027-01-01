package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/cloud"
	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// Cloud servers, DNS records and wildcard certificates. See
// docs/adr/0044-cloud-servers-dns-and-wildcards.md.

// CloudProvider is a provider and whether its token is set.
type CloudProvider struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Configured bool   `json:"configured"`
}

func (s *server) getCloud(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.cp.CloudTokens(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	servers, err := s.cp.CloudServers(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	providers := []CloudProvider{}
	for _, p := range cloud.Providers {
		c := CloudProvider{ID: p, Title: cloud.Title(p)}
		for _, t := range tokens {
			c.Configured = c.Configured || t.Provider == p
		}
		providers = append(providers, c)
	}
	if servers == nil {
		servers = []state.CloudServer{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": providers, "servers": servers})
}

// TokenRequest is the body of PUT /api/v1/cloud/providers/{provider}/token and
// PUT /api/v1/dns.
type TokenRequest struct {
	Token string `json:"token"`
}

func (s *server) setCloudToken(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	if err := s.cp.SaveCloudToken(r.Context(), r.PathValue("provider"), req.Token); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) deleteCloudToken(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteCloudToken(r.Context(), r.PathValue("provider")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) cloudOptions(w http.ResponseWriter, r *http.Request) {
	o, err := s.cp.CloudOptions(r.Context(), r.PathValue("provider"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (s *server) createCloudServer(w http.ResponseWriter, r *http.Request) {
	var req controlplane.CreateCloudServerRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	c, err := s.cp.CreateCloudServer(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *server) removeCloudServer(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.RemoveCloudServer(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DomainRequest is the body of PUT /api/v1/projects/{project}/domains/{host}.
// It changes what it names and leaves the rest.
type DomainRequest struct {
	// Proxied sends the domain through Cloudflare's proxy.
	Proxied *bool `json:"proxied"`
	// NoCache asks Cloudflare to store none of the domain's answers.
	NoCache *bool `json:"no_cache"`
}

// TunnelRequest is the body of PUT /api/v1/nodes/{id}/tunnel.
type TunnelRequest struct {
	// AccountID is the Cloudflare account the tunnel is made in; it may be
	// left out when the token sees the domains of only one.
	AccountID string `json:"account_id,omitempty"`
}

func (s *server) enableTunnel(w http.ResponseWriter, r *http.Request) {
	var req TunnelRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	n, err := s.cp.EnableTunnel(r.Context(), r.PathValue("id"), req.AccountID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *server) disableTunnel(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DisableTunnel(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) clearCache(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.ClearCache(r.Context(), r.PathValue("project"), r.PathValue("host")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) setDomain(w http.ResponseWriter, r *http.Request) {
	var req DomainRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if err := s.cp.SetDomainCloudflare(r.Context(), r.PathValue("project"), r.PathValue("host"), state.CloudflareChange{Proxied: req.Proxied, NoCache: req.NoCache}); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) projectDNS(w http.ResponseWriter, r *http.Request) {
	st, err := s.cp.ProjectDNS(r.Context(), r.PathValue("project"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) getDNS(w http.ResponseWriter, r *http.Request) {
	st, err := s.cp.DNSStatus(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) setDNS(w http.ResponseWriter, r *http.Request) {
	var req TokenRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	st, err := s.cp.SaveDNSToken(r.Context(), req.Token)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) deleteDNS(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.DeleteDNSToken(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) checkDNS(w http.ResponseWriter, r *http.Request) {
	st, err := s.cp.CheckDNS(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) listCertificates(w http.ResponseWriter, r *http.Request) {
	list, err := s.cp.Wildcards(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"certificates": list})
}

// CertificateRequest is the body of POST /api/v1/certificates.
type CertificateRequest struct {
	Name string `json:"name"`
}

func (s *server) addCertificate(w http.ResponseWriter, r *http.Request) {
	var req CertificateRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	c, err := s.cp.AddWildcard(r.Context(), req.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *server) removeCertificate(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.RemoveWildcard(r.Context(), r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) renewCertificate(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.RenewWildcard(r.Context(), r.PathValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
