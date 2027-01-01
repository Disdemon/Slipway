package api

import (
	"maps"
	"net/http"
	"slices"

	"github.com/Disdemon/DokForge/internal/dbdata"
)

// The Data tab of a database. Developers and up may use it, as they may
// open the database's console, which shows the same. The audit log has who
// looked at which table and what was run, never what the rows hold. See
// docs/adr/0061-database-data.md.

func (s *server) dataTables(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.DataTables(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tables": out})
}

func (s *server) databaseHealth(w http.ResponseWriter, r *http.Request) {
	out, err := s.cp.DatabaseHealth(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// QueryStatsRequest is the body of PUT .../services/{name}/query-stats.
type QueryStatsRequest struct {
	On bool `json:"on"`
}

func (s *server) setQueryStats(w http.ResponseWriter, r *http.Request) {
	var req QueryStatsRequest
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	view, err := s.cp.SetQueryStats(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.On)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// DataRowsRequest asks for a page of a table. It is a body, not a query,
// so that what someone looks for stays out of proxies' logs.
type DataRowsRequest struct {
	Schema string `json:"schema,omitempty"`
	Table  string `json:"table"`
	// Column, Op and Value filter; see dbdata.Filter.
	Column string `json:"column,omitempty"`
	Op     string `json:"op,omitempty"`
	Value  string `json:"value,omitempty"`
	Sort   string `json:"sort,omitempty"`
	Desc   bool   `json:"desc,omitempty"`
	After  string `json:"after,omitempty"`
}

func (s *server) dataRows(w http.ResponseWriter, r *http.Request) {
	var req DataRowsRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	auditNoteFrom(r.Context()).set("request", map[string]any{"schema": req.Schema, "table": req.Table, "filtered_by": req.Column})
	p := dbdata.PageRequest{Schema: req.Schema, Table: req.Table, Sort: req.Sort, Desc: req.Desc, After: req.After}
	if req.Column != "" || req.Value != "" {
		p.Filter = &dbdata.Filter{Column: req.Column, Op: req.Op, Value: req.Value}
	}
	out, err := s.cp.DataRows(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), p)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// DataQueryRequest is SQL to run. Without Write, the database refuses to
// change anything.
type DataQueryRequest struct {
	SQL   string `json:"sql"`
	Write bool   `json:"write,omitempty"`
}

func (s *server) dataQuery(w http.ResponseWriter, r *http.Request) {
	var req DataQueryRequest
	if !decodeStrict(w, r, &req, 256<<10) {
		return
	}
	sql := req.SQL
	if q := []rune(sql); len(q) > 2000 {
		sql = string(q[:2000]) + "…"
	}
	auditNoteFrom(r.Context()).set("request", map[string]any{"sql": redactLine(sql), "write": req.Write})
	out, err := s.cp.DataQuery(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req.SQL, req.Write)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

func (s *server) changeData(w http.ResponseWriter, r *http.Request) {
	var req dbdata.Change
	if !decodeStrict(w, r, &req, 4<<20) {
		return
	}
	auditNoteFrom(r.Context()).set("request", map[string]any{"schema": req.Schema, "table": req.Table, "action": req.Action,
		"row": req.Key, "columns": slices.Sorted(maps.Keys(req.Values))})
	if err := s.cp.ChangeData(r.Context(), r.PathValue("project"), environment(r), r.PathValue("name"), req); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
