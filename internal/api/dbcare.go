package api

import "net/http"

// A database's passwords, look-only logins, version and connection pool; see
// docs/adr/0119-database-care.md.

func (s *server) passwordUse(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.PasswordUse(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) changeDatabasePassword(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.ChangePassword(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) databaseLogins(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.DatabaseLogins(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) addLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Who is whom the login is for. Its name is that and _readonly.
		Who string `json:"who"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.AddLogin(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Who)
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *server) removeLogin(w http.ResponseWriter, r *http.Request) {
	if err := s.cp.RemoveLogin(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), r.PathValue("login")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) upgradeChoice(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.UpgradeChoice(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) upgradeDatabase(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// To is the version to move to.
		To string `json:"to"`
		// Practice copies the data and throws the copy away.
		Practice bool `json:"practice"`
	}
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	v, err := s.cp.UpgradeDatabase(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.To, req.Practice)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) cancelDatabaseUpgrade(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.CancelDatabaseUpgrade(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) returnDatabaseUpgrade(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.ReturnDatabaseUpgrade(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) cleanDatabaseUpgrade(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.CleanDatabaseUpgrade(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) pool(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.Pool(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) setPool(w http.ResponseWriter, r *http.Request) {
	var req struct {
		// Apps are the services that connect through the pool from now on.
		// Those that do already go on doing so.
		Apps []string `json:"apps"`
	}
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	v, err := s.cp.SetPool(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.Apps)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}

func (s *server) removePool(w http.ResponseWriter, r *http.Request) {
	v, err := s.cp.RemovePool(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, v)
}
