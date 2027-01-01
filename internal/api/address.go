package api

import (
	"net/http"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

// The dashboard's own addresses. See
// docs/adr/0133-the-dashboards-own-address.md.

// ownerOnly refuses everyone but the Owner. The main address is where links
// and sign-ins lead: an Admin who could lead them to a server of their own
// could become the Owner (ADR-125).
func (s *server) ownerOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if principalFrom(r.Context()).User.Role != state.RoleOwner {
			writeError(w, http.StatusForbidden, "only the Owner changes the dashboard's address")
			return
		}
		h(w, r)
	}
}

func (s *server) listAddresses(w http.ResponseWriter, r *http.Request) {
	a, err := s.cp.Addresses(r.Context())
	s.addresses(w, a, err)
}

func (s *server) addAddress(w http.ResponseWriter, r *http.Request) {
	a, err := s.cp.AddAddress(r.Context(), r.PathValue("domain"))
	s.addresses(w, a, err)
}

func (s *server) removeAddress(w http.ResponseWriter, r *http.Request) {
	a, err := s.cp.RemoveAddress(r.Context(), r.PathValue("domain"))
	s.addresses(w, a, err)
}

func (s *server) useAddress(w http.ResponseWriter, r *http.Request) {
	a, err := s.cp.UseAddress(r.Context(), r.PathValue("domain"))
	s.addresses(w, a, err)
}

func (s *server) addresses(w http.ResponseWriter, a controlplane.PanelAddresses, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// addressCheck takes the request dokd makes to find out whether a domain
// leads here. It tells others nothing.
func (s *server) addressCheck(w http.ResponseWriter, r *http.Request) {
	if !s.cp.AddressCheckArrived(r.PathValue("word")) {
		http.NotFound(w, r)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
