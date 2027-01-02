package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/state"
)

// auditActions names what each audited route does (ADR-028). Every route
// that changes something is here, and so are the reads that reveal
// secrets; TestEveryWriteIsAudited keeps it so.
var auditActions = map[string]string{
	"POST /api/v1/auth/login":                                     "auth.login",
	"POST /api/v1/auth/logout":                                    "auth.logout",
	"POST /api/v1/auth/setup":                                     "auth.setup",
	"POST /api/v1/auth/tokens":                                    "auth.cli_login",
	"POST /api/v1/tokens":                                         "token.create",
	"DELETE /api/v1/tokens/{id}":                                  "token.revoke",
	"POST /api/v1/auth/connect":                                   "auth.connect",
	"POST /api/v1/auth/totp/setup":                                "auth.totp.setup",
	"POST /api/v1/auth/totp/enable":                               "auth.totp.enable",
	"POST /api/v1/auth/totp/disable":                              "auth.totp.disable",
	"POST /api/v1/auth/totp/recovery-codes":                       "auth.totp.recovery_codes",
	"POST /api/v1/auth/password":                                  "auth.password.change",
	"POST /api/v1/members":                                        "member.add",
	"PUT /api/v1/members/{id}":                                    "member.update",
	"PATCH /api/v1/members/{id}":                                  "member.update",
	"POST /api/v1/members/{id}/password":                          "member.password_reset",
	"DELETE /api/v1/members/{id}/totp":                            "member.totp_reset",
	"DELETE /api/v1/members/{id}":                                 "member.remove",
	"PUT /api/v1/home":                                            "home.set",
	"PUT /api/v1/image-scans":                                     "image_scan.settings",
	"POST /api/v1/projects/{project}/services/{name}/scan":        "image_scan.run",
	"POST /api/v1/projects/{project}/services/{name}/scan/accept": "image_scan.accept",
	"PUT /api/v1/brand":                                           "brand.set", "PUT /api/v1/brand/logo": "brand.logo.set", "DELETE /api/v1/brand/logo": "brand.logo.remove",
	"PUT /api/v1/team":                                                         "team.settings.set",
	"GET /api/v1/auth/sso/{provider}/callback":                                 "auth.sso",
	"POST /api/v1/auth/passkey/finish":                                         "auth.passkey",
	"POST /api/v1/passkeys":                                                    "auth.passkey.add",
	"DELETE /api/v1/passkeys/{id}":                                             "auth.passkey.remove",
	"POST /api/v1/devices":                                                     "device.add",
	"PATCH /api/v1/devices/{id}":                                               "device.update",
	"DELETE /api/v1/devices/{id}":                                              "device.remove",
	"PUT /api/v1/sso/{provider}":                                               "sso.provider.set",
	"PATCH /api/v1/sso/{provider}":                                             "sso.provider.set",
	"DELETE /api/v1/sso/{provider}":                                            "sso.provider.remove",
	"POST /api/v1/join-tokens":                                                 "node.join_token",
	"DELETE /api/v1/nodes/{id}":                                                "node.remove",
	"PUT /api/v1/nodes/{id}/builder":                                           "node.builder.set",
	"DELETE /api/v1/nodes/{id}/builder":                                        "node.builder.unset",
	"PUT /api/v1/nodes/{id}/tunnel":                                            "node.tunnel.on",
	"DELETE /api/v1/nodes/{id}/tunnel":                                         "node.tunnel.off",
	"POST /api/v1/nodes/{id}/beside/domains":                                   "node.beside.domain",
	"POST /api/v1/nodes/{id}/beside/ports":                                     "node.beside.ports",
	"POST /api/v1/nodes/{id}/beside/platform":                                  "node.beside.platform",
	"POST /api/v1/nodes/{id}/beside/apps":                                      "node.beside.move",
	"POST /api/v1/nodes/{id}/beside/apps/back":                                 "node.beside.move_back",
	"POST /api/v1/projects/{project}/services/{name}/copy-old":                 "service.copy_old",
	"POST /api/v1/projects/{project}/domains/{host}/clear-cache":               "domain.cache.clear",
	"POST /api/v1/nodes/{id}/prune":                                            "node.prune",
	"POST /api/v1/nodes/{id}/updates/check":                                    "node.updates.check",
	"POST /api/v1/nodes/{id}/updates/install":                                  "node.updates.install",
	"POST /api/v1/nodes/{id}/restart":                                          "node.restart",
	"POST /api/v1/projects":                                                    "project.create",
	"POST /api/v1/move-in":                                                     "movein.read",
	"POST /api/v1/move-in/{id}":                                                "movein.make",
	"DELETE /api/v1/projects/{project}":                                        "project.delete",
	"PUT /api/v1/projects/{project}/previews":                                  "preview.settings.set",
	"PATCH /api/v1/projects/{project}/previews":                                "preview.settings.set",
	"POST /api/v1/projects/{project}/previews":                                 "preview.create",
	"DELETE /api/v1/projects/{project}/previews":                               "preview.disable",
	"DELETE /api/v1/projects/{project}/previews/{environment}":                 "preview.remove",
	"PUT /api/v1/projects/{project}/shared":                                    "shared.set",
	"PUT /api/v1/projects/{project}/secret-store":                              "secret_store.set",
	"DELETE /api/v1/projects/{project}/secret-store":                           "secret_store.remove",
	"POST /api/v1/projects/{project}/secret-store/sync":                        "secret_store.sync",
	"PATCH /api/v1/projects/{project}/environments/{environment}":              "environment.update",
	"POST /api/v1/projects/{project}/changes/deploy":                           "changes.deploy",
	"POST /api/v1/projects/{project}/changes/discard":                          "changes.discard",
	"POST /api/v1/projects/{project}/changes/copy":                             "changes.copy",
	"POST /api/v1/projects/{project}/services/{name}/duplicate":                "service.duplicate",
	"POST /api/v1/projects/{project}/environments":                             "environment.create",
	"DELETE /api/v1/projects/{project}/environments/{environment}":             "environment.delete",
	"PUT /api/v1/projects/{project}/stacks/{name}":                             "stack.put",
	"POST /api/v1/projects/{project}/stacks/{name}/apply":                      "stack.apply",
	"POST /api/v1/projects/{project}/stacks/{name}/update":                     "stack.update",
	"DELETE /api/v1/projects/{project}/stacks/{name}":                          "stack.delete",
	"POST /api/v1/sources":                                                     "source.upload",
	"POST /api/v1/projects/{project}/eject":                                    "project.eject",
	"POST /api/v1/projects/{project}/templates/{name}":                         "template.deploy",
	"PUT /api/v1/projects/{project}/services/{name}":                           "service.put",
	"DELETE /api/v1/projects/{project}/services/{name}":                        "service.delete",
	"PUT /api/v1/projects/{project}/services/{name}/env":                       "service.env.set",
	"POST /api/v1/projects/{project}/services/{name}/data/rows":                "service.data.view",
	"POST /api/v1/projects/{project}/services/{name}/data/query":               "service.data.query",
	"POST /api/v1/projects/{project}/services/{name}/data/change":              "service.data.change",
	"GET /api/v1/projects/{project}/services/{name}/files/content":             "service.file.view",
	"PUT /api/v1/projects/{project}/services/{name}/files/content":             "service.file.save",
	"POST /api/v1/projects/{project}/services/{name}/files/upload":             "service.file.upload",
	"GET /api/v1/projects/{project}/services/{name}/files/download":            "service.file.download",
	"POST /api/v1/projects/{project}/services/{name}/files/change":             "service.file.change",
	"POST /api/v1/projects/{project}/services/{name}/redeploy":                 "service.redeploy",
	"PUT /api/v1/projects/{project}/services/{name}/domains/{host}":            "service.domain.set",
	"DELETE /api/v1/projects/{project}/services/{name}/domains/{host}":         "service.domain.remove",
	"PUT /api/v1/projects/{project}/services/{name}/image":                     "service.image",
	"PATCH /api/v1/projects/{project}/services/{name}/settings":                "service.settings",
	"PUT /api/v1/projects/{project}/services/{name}/files":                     "service.file.set",
	"DELETE /api/v1/projects/{project}/services/{name}/files":                  "service.file.remove",
	"PUT /api/v1/projects/{project}/services/{name}/pre-deploy":                "service.pre_deploy",
	"PUT /api/v1/projects/{project}/services/{name}/replicas":                  "service.scale",
	"PUT /api/v1/projects/{project}/services/{name}/autoscale":                 "service.autoscale_set",
	"DELETE /api/v1/projects/{project}/services/{name}/autoscale":              "service.autoscale_off",
	"POST /api/v1/projects/{project}/services/{name}/move":                     "service.move",
	"POST /api/v1/projects/{project}/services/{name}/move/cancel":              "service.move_cancel",
	"POST /api/v1/projects/{project}/services/{name}/move/cleanup":             "service.move_cleanup",
	"PUT /api/v1/projects/{project}/services/{name}/source":                    "service.source",
	"PUT /api/v1/projects/{project}/services/{name}/watch":                     "service.watch",
	"PUT /api/v1/projects/{project}/services/{name}/wait-for-ci":               "service.wait_for_ci",
	"PUT /api/v1/projects/{project}/services/{name}/build-limit":               "service.build_limit",
	"PUT /api/v1/projects/{project}/services/{name}/public":                    "database.public",
	"POST /api/v1/projects/{project}/services/{name}/rollback":                 "service.rollback",
	"POST /api/v1/projects/{project}/services/{name}/builds":                   "service.build",
	"POST /api/v1/projects/{project}/services/{name}/builds/{number}/cancel":   "service.build_cancel",
	"GET /api/v1/projects/{project}/services/{name}/webhook":                   "service.webhook.view",
	"GET /api/v1/projects/{project}/services/{name}/deploy-link":               "service.deploy_link.view",
	"POST /api/v1/projects/{project}/services/{name}/deploy-link":              "service.deploy_link.create",
	"DELETE /api/v1/projects/{project}/services/{name}/deploy-link":            "service.deploy_link.delete",
	"DELETE /api/v1/github":                                                    "github.disconnect",
	"POST /api/v1/github/manifest":                                             "github.manifest",
	"POST /api/v1/github/connect":                                              "github.connect",
	"POST /api/v1/github/installations":                                        "github.installations",
	"POST /api/v1/git/connections":                                             "git.connect",
	"DELETE /api/v1/git/connections/{id}":                                      "git.disconnect",
	"POST /api/v1/registries":                                                  "registry.sign_in",
	"DELETE /api/v1/registries/{id}":                                           "registry.sign_out",
	"PUT /api/v1/ai":                                                           "ai.set",
	"DELETE /api/v1/ai":                                                        "ai.delete",
	"POST /api/v1/projects/{project}/services/{name}/diagnoses":                "service.diagnose",
	"POST /api/v1/projects/{project}/services/{name}/diagnoses/{number}/fix":   "ai.fix.write",
	"POST /api/v1/ai/ask":                                                      "ai.ask",
	"POST /api/v1/projects/{project}/ai/plans":                                 "ai.plan.propose",
	"POST /api/v1/projects/{project}/ai/plans/{id}/approve":                    "ai.plan.approve",
	"POST /api/v1/projects/{project}/ai/plans/{id}/deny":                       "ai.plan.deny",
	"POST /api/v1/projects/{project}/ai/plans/{id}/undo":                       "ai.plan.undo",
	"POST /api/v1/ai/policies":                                                 "ai.policy.add",
	"DELETE /api/v1/ai/policies/{id}":                                          "ai.policy.remove",
	"PUT /api/v1/alert-rules/{rule}":                                           "alert.rule.set",
	"DELETE /api/v1/alert-rules/{rule}":                                        "alert.rule.reset",
	"PUT /api/v1/projects/{project}/alert-rules/{rule}":                        "alert.rule.project.set",
	"DELETE /api/v1/projects/{project}/alert-rules/{rule}":                     "alert.rule.project.reset",
	"PUT /api/v1/log-settings":                                                 "log.settings.set",
	"PATCH /api/v1/log-settings":                                               "log.settings.set",
	"POST /api/v1/log-drains":                                                  "log.drain.add",
	"DELETE /api/v1/log-drains/{id}":                                           "log.drain.delete",
	"POST /api/v1/log-drains/{id}/test":                                        "log.drain.test",
	"POST /api/v1/alert-channels":                                              "alert.channel.add",
	"DELETE /api/v1/alert-channels/{id}":                                       "alert.channel.delete",
	"POST /api/v1/alert-channels/{id}/test":                                    "alert.channel.test",
	"PUT /api/v1/alert-channels/{id}/rules":                                    "alert.channel.rules",
	"PUT /api/v1/cloud/providers/{provider}/token":                             "cloud.token.set",
	"DELETE /api/v1/cloud/providers/{provider}/token":                          "cloud.token.delete",
	"POST /api/v1/cloud/servers":                                               "cloud.server.create",
	"DELETE /api/v1/cloud/servers/{id}":                                        "cloud.server.destroy",
	"PUT /api/v1/addresses/{domain}":                                           "address.add",
	"DELETE /api/v1/addresses/{domain}":                                        "address.remove",
	"POST /api/v1/addresses/{domain}/main":                                     "address.main",
	"PUT /api/v1/dns":                                                          "dns.token.set",
	"DELETE /api/v1/dns":                                                       "dns.token.delete",
	"POST /api/v1/dns/check":                                                   "dns.check",
	"POST /api/v1/certificates":                                                "certificate.add",
	"PUT /api/v1/projects/{project}/domains/{host}":                            "domain.set",
	"PUT /api/v1/projects/{project}/domains/{host}/rules":                      "domain.rules",
	"PUT /api/v1/projects/{project}/services/{name}/maintenance":               "service.maintenance",
	"PUT /api/v1/projects/{project}/services/{name}/sleep":                     "service.sleep",
	"POST /api/v1/projects/{project}/services/{name}/wake":                     "service.wake",
	"DELETE /api/v1/certificates/{name}":                                       "certificate.remove",
	"POST /api/v1/certificates/{name}/renew":                                   "certificate.renew",
	"PUT /api/v1/smtp":                                                         "smtp.set",
	"DELETE /api/v1/smtp":                                                      "smtp.delete",
	"POST /api/v1/smtp/test":                                                   "smtp.test",
	"PUT /api/v1/backup-storage":                                               "backup_storage.set",
	"DELETE /api/v1/backup-storage":                                            "backup_storage.delete",
	"GET /api/v1/backup-repositories/{id}/password":                            "backup.password",
	"POST /api/v1/projects/{project}/services/{name}/crons":                    "cron.create",
	"PATCH /api/v1/projects/{project}/services/{name}/crons/{job}":             "cron.update",
	"DELETE /api/v1/projects/{project}/services/{name}/crons/{job}":            "cron.delete",
	"POST /api/v1/projects/{project}/services/{name}/crons/{job}/run":          "cron.run",
	"POST /api/v1/projects/{project}/services/{name}/backups":                  "backup.now",
	"POST /api/v1/projects/{project}/services/{name}/backups/{number}/restore": "backup.restore",
	"GET /api/v1/projects/{project}/services/{name}/backups/{number}/download": "backup.download",
	"PUT /api/v1/projects/{project}/services/{name}/volume-backup":             "backup.volume_settings",
	"PATCH /api/v1/projects/{project}/services/{name}/backup-schedule":         "backup.schedule",
	"POST /api/v1/projects/{project}/services/{name}/copy-from":                "database.copy",
	"POST /api/v1/projects/{project}/services/{name}/drills":                   "drill.run",
	"PUT /api/v1/projects/{project}/services/{name}/drill":                     "drill.settings",
	"PATCH /api/v1/projects/{project}/services/{name}/drill":                   "drill.settings",
	"PUT /api/v1/projects/{project}/services/{name}/query-stats":               "database.query_stats",
	"PUT /api/v1/projects/{project}/services/{name}/failover":                  "failover.on",
	"DELETE /api/v1/projects/{project}/services/{name}/failover":               "failover.off",
	"POST /api/v1/projects/{project}/services/{name}/failover/switch":          "failover.switch",
	"POST /api/v1/projects/{project}/services/{name}/failover/replace":         "failover.replace",
	"POST /api/v1/projects/{project}/services/{name}/password":                 "database.password",
	"POST /api/v1/projects/{project}/services/{name}/logins":                   "database.login_add",
	"DELETE /api/v1/projects/{project}/services/{name}/logins/{login}":         "database.login_remove",
	"POST /api/v1/projects/{project}/services/{name}/upgrade":                  "database.upgrade",
	"DELETE /api/v1/projects/{project}/services/{name}/upgrade":                "database.upgrade_cancel",
	"POST /api/v1/projects/{project}/services/{name}/upgrade/back":             "database.upgrade_back",
	"DELETE /api/v1/projects/{project}/services/{name}/upgrade/left":           "database.upgrade_clean",
	"POST /api/v1/projects/{project}/left-databases/{id}":                      "database.use_left",
	"PUT /api/v1/projects/{project}/services/{name}/pool":                      "database.pool_on",
	"DELETE /api/v1/projects/{project}/services/{name}/pool":                   "database.pool_off",
	"PUT /api/v1/projects/{project}/services/{name}/pitr":                      "pitr.settings",
	"POST /api/v1/projects/{project}/services/{name}/pitr/restore":             "pitr.restore",
	"POST /api/v1/projects/{project}/services/{name}/switch":                   "database.switch",
	"POST /api/v1/projects/{project}/template":                                 "template.save",
	"DELETE /api/v1/own-templates/{name}":                                      "template.remove",
	"POST /api/v1/template-catalogues":                                         "template_catalogue.add",
	"POST /api/v1/template-catalogues/refresh":                                 "template_catalogue.refresh",
	"PUT /api/v1/template-catalogues/{id}":                                     "template_catalogue.update",
	"DELETE /api/v1/template-catalogues/{id}":                                  "template_catalogue.remove",
	"PUT /api/v1/audit/settings":                                               "audit.retention.set",
	"POST /api/v1/upgrade":                                                     "upgrade.start",
	"POST /api/v1/upgrade/servers":                                             "upgrade.servers",
	"POST /api/v1/control-plane-backup/key":                                    "control_plane_backup.key",
	"DELETE /api/v1/control-plane-backup/key":                                  "control_plane_backup.off",
	"POST /api/v1/control-plane-backup/run":                                    "control_plane_backup.run",
	"GET /api/v1/audit/export":                                                 "audit.export",
	"POST /api/v1/projects/{project}/uptime/checks":                            "uptime.check.create",
	"PATCH /api/v1/projects/{project}/uptime/checks/{id}":                      "uptime.check.update",
	"DELETE /api/v1/projects/{project}/uptime/checks/{id}":                     "uptime.check.delete",
	"POST /api/v1/uptime/probes":                                               "uptime.probe.create",
	"DELETE /api/v1/uptime/probes/{id}":                                        "uptime.probe.delete",
	"POST /api/v1/status-pages":                                                "status_page.create",
	"PUT /api/v1/status-pages/{id}":                                            "status_page.update",
	"PATCH /api/v1/status-pages/{id}":                                          "status_page.update",
	"DELETE /api/v1/status-pages/{id}":                                         "status_page.delete",
	"POST /api/v1/status-pages/{id}/incidents":                                 "incident.open",
	"POST /api/v1/incidents/{id}/updates":                                      "incident.update",
}

// secretKey matches the names of JSON fields whose values are left out of
// audit details. A field of an object, such as a service's secrets, keeps
// its name. So do a template's inputs: which are secret is the template's to
// say, and their names do not tell.
var secretKey = regexp.MustCompile(`(?i)pass|secret|token|key|code|private|credential|pem|cert|url|header|compose|content|manifest|toml|variables|inputs`)

// privateBody are the actions whose requests hold people's rows, SQL or files,
// under names that do not say so. Only their handlers put any of it in the
// log, once they know what it is; one refused or not understood leaves its
// size.
var privateBody = map[string]bool{
	"service.data.view": true, "service.data.query": true, "service.data.change": true,
	"service.file.save": true, "service.file.upload": true,
}

// redact returns v with secret values replaced and long strings cut.
func redact(v any, secret bool) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = redact(x, secret || secretKey.MatchString(k))
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = redact(x, secret)
		}
		return out
	case string:
		switch {
		case secret && t != "":
			return "[redacted]"
		case len(t) > 500:
			return fmt.Sprintf("[%d characters]", len(t))
		}
	}
	return v
}

// auditBody reads a request's body for the audit details and puts it back
// for the handler.
func auditBody(r *http.Request) any {
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	// Clients send JSON; a body without a type is read as JSON too.
	if ct != "application/json" && ct != "" {
		if r.ContentLength > 0 {
			return map[string]any{"content_type": ct, "bytes": r.ContentLength}
		}
		return nil
	}
	const max = 256 << 10
	buf, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(buf), r.Body), r.Body}
	if err != nil || len(buf) > max {
		return map[string]any{"bytes": r.ContentLength}
	}
	var v any
	if json.Unmarshal(buf, &v) != nil {
		return nil
	}
	return redact(v, false)
}

// statusWriter keeps the status a handler answers with.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// memberEmail is the email of the member with this id, or "" when there is
// none.
func (s *server) memberEmail(ctx context.Context, id string) string {
	if id == "" || s.auth == nil {
		return ""
	}
	ms, err := s.auth.ListMembers(ctx)
	if err != nil {
		return ""
	}
	for _, m := range ms {
		if m.ID == id {
			return m.Email
		}
	}
	return ""
}

var pathWildcard = regexp.MustCompile(`\{([a-z]+)\}`)

// audited records requests to the routes in auditActions; others pass
// through untouched.
func (s *server) audited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		action, ok := auditActions[r.Pattern]
		if !ok {
			h(w, r)
			return
		}
		p, signedIn := r.Context().Value(principalKey{}).(principal)
		if !signedIn && r.Pattern == "POST /api/v1/auth/logout" {
			// Whose session is ending, while it still exists.
			if q, err := s.authenticate(r); err == nil {
				p, signedIn = q, true
			}
		}
		if !signedIn && r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, strangerBody)
		}
		var body any
		switch {
		case privateBody[action]:
			body = map[string]any{"bytes": r.ContentLength}
		case signedIn:
			body = auditBody(r)
		default:
			body = strangerDetails(auditBody(r))
		}
		// A member is named by email, looked up before a removal.
		member := ""
		if strings.HasPrefix(action, "member.") {
			member = s.memberEmail(r.Context(), r.PathValue("id"))
			if m, ok := body.(map[string]any); ok && member == "" {
				member, _ = m["email"].(string)
			}
		}
		sw := &statusWriter{ResponseWriter: w}
		note := &auditNote{}
		aborted := false
		func() {
			// A download that breaks off ends this way, and is recorded too.
			defer func() {
				if v := recover(); v == http.ErrAbortHandler {
					aborted = true
				} else if v != nil {
					panic(v)
				}
			}()
			h(sw, r.WithContext(context.WithValue(r.Context(), auditNoteKey{}, note)))
		}()

		client := clientOf(r)
		client.UserAgent = cut(client.UserAgent, 500)
		e := state.AuditEntry{Action: action, Address: client.Address, UserAgent: client.UserAgent, Status: sw.status,
			Project: r.PathValue("project"), Environment: r.PathValue("environment")}
		if sw.status == 0 {
			e.Status = http.StatusOK
		}
		if e.Environment == "" {
			e.Environment = r.URL.Query().Get("environment")
		}
		// Some routes name these in the body instead.
		if m, ok := body.(map[string]any); ok {
			if s, _ := m["environment"].(string); e.Environment == "" {
				e.Environment = s
			}
			switch s, _ := m["name"].(string); action {
			case "project.create":
				e.Project = s
			case "environment.create":
				e.Environment = s
			case "auth.connect":
				// What the tool sent is long and means nothing to people.
				delete(m, "request")
			case "ai.ask":
				e.Project, _ = m["project"].(string)
				// What people type may be private, or a secret.
				delete(m, "question")
				delete(m, "earlier")
			}
		}
		details := map[string]any{}
		for _, m := range pathWildcard.FindAllStringSubmatch(r.Pattern, -1) {
			switch name := m[1]; name {
			case "project", "environment":
			case "name", "id", "rule":
				e.Target = r.PathValue(name)
			case "domain":
				if strings.HasPrefix(action, "address.") {
					e.Target = r.PathValue(name)
				} else {
					details[name] = r.PathValue(name)
				}
			default:
				details[name] = r.PathValue(name)
			}
		}
		if member != "" {
			if e.Target != "" {
				details["id"] = e.Target
			}
			e.Target = member
		}
		if body != nil {
			details["request"] = body
		}
		if askedFor(r.Context()) {
			details["asked_ai"] = true
		}
		for k, v := range note.details {
			details[k] = v
		}
		if q := r.URL.Query(); len(q) > 0 && r.Method == http.MethodGet && signedIn {
			details["query"] = redact(anyMap(q), false)
		}
		switch {
		case !signedIn && note.who != nil:
			// A sign-in with no email in its body names who it was for.
			e.ActorKind, e.Actor = state.ActorAnonymous, note.who.Email
			if e.Status < 300 && note.who.ID != "" {
				e.ActorKind, e.ActorID = state.ActorUser, note.who.ID
			}
		case signedIn:
			e.ActorKind, e.ActorID, e.Actor = state.ActorUser, p.User.ID, p.User.Email
			if p.Token != nil {
				e.ActorKind, e.Token = state.ActorToken, p.Token.Name
			}
		default:
			// A sign-in names the account it was for.
			e.ActorKind = state.ActorAnonymous
			if m, ok := body.(map[string]any); ok {
				e.Actor, _ = m["email"].(string)
			}
			if e.Status < 300 && e.Actor != "" {
				e.ActorKind = state.ActorUser
			}
		}
		if !signedIn && e.Status >= 400 {
			ok, leftOut := s.refusals.room(auth.Network(client.Address), time.Now())
			if !ok {
				return
			}
			if leftOut > 0 {
				details["left_out"] = leftOut
			}
		}
		e.Details, _ = json.Marshal(details)
		s.cp.RecordAudit(r.Context(), e)
		if aborted {
			panic(http.ErrAbortHandler)
		}
	}
}

// auditNote lets a handler add to its audit entry: who signed in, when
// the request did not say, and details.
type auditNote struct {
	who     *state.User
	details map[string]any
}

type auditNoteKey struct{}

// auditNoteFrom returns the request's note; outside audited, one nobody
// reads.
func auditNoteFrom(ctx context.Context) *auditNote {
	if n, ok := ctx.Value(auditNoteKey{}).(*auditNote); ok {
		return n
	}
	return &auditNote{}
}

func (n *auditNote) actor(u state.User) { n.who = &u }

func (n *auditNote) set(k string, v any) {
	if n.details == nil {
		n.details = map[string]any{}
	}
	n.details[k] = v
}

func anyMap(q map[string][]string) map[string]any {
	out := make(map[string]any, len(q))
	for k, v := range q {
		out[k] = strings.Join(v, ",")
	}
	return out
}

// AuditPage is the body of GET /api/v1/audit: entries newest first, and
// the before= that lists the next older page, or 0 at the end.
type AuditPage struct {
	Entries []state.AuditEntry `json:"entries"`
	Next    int64              `json:"next,omitempty"`
}

// auditFilter reads the filters of GET /api/v1/audit and its export:
// actor, action, project, since and until (RFC 3339), before and limit.
func auditFilter(r *http.Request) (state.AuditFilter, error) {
	q := r.URL.Query()
	f := state.AuditFilter{Actor: q.Get("actor"), Action: q.Get("action"), Project: q.Get("project")}
	for name, t := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if v := q.Get(name); v != "" {
			var err error
			if *t, err = time.Parse(time.RFC3339, v); err != nil {
				return f, fmt.Errorf("%s must be a time such as 2026-12-01T00:00:00Z", name)
			}
		}
	}
	for name, n := range map[string]*int64{"before": &f.Before} {
		if v := q.Get(name); v != "" {
			var err error
			if *n, err = strconv.ParseInt(v, 10, 64); err != nil || *n < 1 {
				return f, fmt.Errorf("%s must be an entry number", name)
			}
		}
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > state.MaxAuditPage {
			return f, fmt.Errorf("limit must be 1 to %d", state.MaxAuditPage)
		}
		f.Limit = n
	}
	return f, nil
}

func (s *server) listAudit(w http.ResponseWriter, r *http.Request) {
	f, err := auditFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if f.Limit == 0 {
		f.Limit = 100
	}
	entries, err := s.cp.Audit(r.Context(), f)
	if err != nil {
		s.fail(w, err)
		return
	}
	page := AuditPage{Entries: entries}
	if len(entries) == f.Limit && entries[len(entries)-1].Seq > 1 {
		page.Next = entries[len(entries)-1].Seq
	}
	writeJSON(w, http.StatusOK, page)
}

// maxAuditExport is the most entries one export holds.
const maxAuditExport = 200_000

// exportAudit writes the entries that match the filters as a JSON array or,
// with format=csv, as CSV, newest first.
func (s *server) exportAudit(w http.ResponseWriter, r *http.Request) {
	f, err := auditFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	format := r.URL.Query().Get("format")
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		writeError(w, http.StatusBadRequest, "format must be json or csv")
		return
	}
	limit := f.Limit
	f.Limit = state.MaxAuditPage
	var out []state.AuditEntry
	for {
		page, err := s.cp.Audit(r.Context(), f)
		if err != nil {
			s.fail(w, err)
			return
		}
		out = append(out, page...)
		if len(page) < f.Limit || len(out) >= maxAuditExport || (limit > 0 && len(out) >= limit) {
			break
		}
		f.Before = page[len(page)-1].Seq
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	name := "dokforge-audit-" + time.Now().UTC().Format("2006-01-02") + "." + format
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	if format == "json" {
		if out == nil {
			out = []state.AuditEntry{}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"seq", "at", "actor_kind", "actor", "token", "address", "user_agent", "action",
		"project", "environment", "target", "status", "details", "hash"})
	for _, e := range out {
		_ = cw.Write([]string{strconv.FormatInt(e.Seq, 10), e.At.Format(time.RFC3339Nano), e.ActorKind, e.Actor, e.Token,
			e.Address, e.UserAgent, e.Action, e.Project, e.Environment, e.Target, strconv.Itoa(e.Status), string(e.Details), e.Hash})
	}
	cw.Flush()
}

func (s *server) verifyAudit(w http.ResponseWriter, r *http.Request) {
	c, err := s.cp.VerifyAudit(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// AuditSettings is the body of GET and PUT /api/v1/audit/settings.
type AuditSettings struct {
	// RetentionDays is how long entries are kept: 7 to 3650, or 0 for good.
	RetentionDays int `json:"retention_days"`
}

func (s *server) auditSettings(w http.ResponseWriter, r *http.Request) {
	days, err := s.cp.AuditRetention(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, AuditSettings{RetentionDays: days})
}

func (s *server) setAuditSettings(w http.ResponseWriter, r *http.Request) {
	var req AuditSettings
	if !decodeStrict(w, r, &req, 1<<10) {
		return
	}
	if err := s.cp.SetAuditRetention(r.Context(), req.RetentionDays); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
}
