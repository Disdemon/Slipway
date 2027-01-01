package state

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/seal"
)

func TestAuditLog(t *testing.T) {
	s := openStore(t)
	add := func(e AuditEntry) AuditEntry {
		t.Helper()
		e, err := s.AppendAudit(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	check := func(want bool, broken int64) {
		t.Helper()
		c, err := s.VerifyAudit(ctx)
		if err != nil || c.OK != want || c.BrokenAt != broken {
			t.Fatalf("verify %+v, %v; want ok %v, broken at %d", c, err, want, broken)
		}
	}
	check(true, 0)

	first := add(AuditEntry{At: t0, ActorKind: ActorUser, ActorID: "usr_1", Actor: "owner@example.com", Address: "203.0.113.7",
		UserAgent: "Mozilla", Action: "service.put", Project: "shop", Target: "web", Status: 200,
		Details: json.RawMessage(`{ "image" : "nginx" }`)})
	if first.Seq != 1 || string(first.Details) != `{"image":"nginx"}` || len(first.Hash) != 64 {
		t.Fatalf("first %+v", first)
	}
	add(AuditEntry{At: t0.Add(time.Minute), ActorKind: ActorToken, Actor: "owner@example.com", Token: "ci", Action: "service.env.set",
		Project: "shop", Target: "web", Status: 200})
	add(AuditEntry{At: t0.Add(2 * time.Minute), Action: "build.push", Project: "blog", Target: "site", Details: json.RawMessage(`not json`)})
	add(AuditEntry{At: t0.Add(3 * time.Minute), ActorKind: ActorAnonymous, Actor: "who@example.com", Action: "auth.login", Status: 401})
	check(true, 0)

	list := func(f AuditFilter) []int64 {
		t.Helper()
		es, err := s.ListAudit(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var seqs []int64
		for _, e := range es {
			seqs = append(seqs, e.Seq)
		}
		return seqs
	}
	for _, c := range []struct {
		f    AuditFilter
		want string
	}{
		{AuditFilter{}, "[4,3,2,1]"},
		{AuditFilter{Project: "shop"}, "[2,1]"},
		{AuditFilter{Action: "service."}, "[2,1]"},
		{AuditFilter{Action: "service.put"}, "[1]"},
		{AuditFilter{Actor: "OWNER@"}, "[2,1]"},
		{AuditFilter{Actor: "ci"}, "[2]"},
		{AuditFilter{Since: t0.Add(time.Minute), Until: t0.Add(3 * time.Minute)}, "[3,2]"},
		{AuditFilter{Before: 3, Limit: 1}, "[2]"},
	} {
		if got := jsonOf(list(c.f)); got != c.want {
			t.Errorf("%+v: %s, want %s", c.f, got, c.want)
		}
	}
	es, _ := s.ListAudit(ctx, AuditFilter{Action: "build.push"})
	if e := es[0]; e.ActorKind != ActorSystem || e.Actor != "slipd" || string(e.Details) != "{}" {
		t.Errorf("system entry %+v", e)
	}

	// The table takes no edits.
	if _, err := s.pool.Exec(ctx, "UPDATE audit_log SET actor = 'x'"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("update: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "DELETE FROM audit_log"); err == nil {
		t.Error("delete was allowed")
	}
	if _, err := s.pool.Exec(ctx, "TRUNCATE audit_log"); err == nil {
		t.Error("truncate was allowed")
	}

	// Someone who gets past that is found out.
	tamper := func(q string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, "ALTER TABLE audit_log DISABLE TRIGGER USER; "+q+"; ALTER TABLE audit_log ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	tamper("UPDATE audit_log SET actor = 'someone@else.com' WHERE seq = 2")
	check(false, 2)
	tamper("UPDATE audit_log SET actor = 'owner@example.com' WHERE seq = 2")
	check(true, 0)
	tamper("UPDATE audit_log SET details = '{\"image\":\"evil\"}' WHERE seq = 1")
	check(false, 1)
	tamper("UPDATE audit_log SET details = '{\"image\":\"nginx\"}' WHERE seq = 1")
	tamper("UPDATE audit_log SET status = 200 WHERE seq = 4")
	check(false, 4)
	tamper("UPDATE audit_log SET status = 401 WHERE seq = 4")
	check(true, 0)

	// Rows taken out, from the middle or the end.
	var saved []any
	row := s.pool.QueryRow(ctx, "SELECT "+auditCols+" FROM audit_log WHERE seq = 3")
	e3, prev3, hash3, err := scanAudit(row)
	if err != nil {
		t.Fatal(err)
	}
	saved = []any{e3.Seq, e3.At, e3.ActorKind, e3.ActorID, e3.Actor, e3.Token, e3.Address, e3.UserAgent, e3.Action,
		e3.Project, e3.Environment, e3.Target, e3.Status, string(e3.Details), prev3, hash3}
	restore := "INSERT INTO audit_log (" + auditCols + ") VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)"
	tamper("DELETE FROM audit_log WHERE seq = 3")
	check(false, 3)
	if _, err := s.pool.Exec(ctx, restore, saved...); err != nil {
		t.Fatal(err)
	}
	check(true, 0)
	tamper("DELETE FROM audit_log WHERE seq = 4")
	check(false, 4)

	// An entry made up with another key does not pass as the next one.
	other, _ := seal.NewKey()
	fake := AuditEntry{Seq: 4, At: t0, ActorKind: ActorSystem, Actor: "slipd", Action: "auth.login", Details: json.RawMessage("{}")}
	fakeHash := auditDigest(seal.NewBox(other), hash3, fake)
	if _, err := s.pool.Exec(ctx, restore, fake.Seq, fake.At, fake.ActorKind, "", fake.Actor, "", "", "", fake.Action, "", "", "", 0, "{}",
		hash3, fakeHash); err != nil {
		t.Fatal(err)
	}
	check(false, 4)
	tamper("DELETE FROM audit_log WHERE seq = 4")
	if _, err := s.pool.Exec(ctx, "UPDATE audit_chain SET head_seq = 3, head_hash = $1", hash3); err != nil {
		t.Fatal(err)
	}
	check(true, 0)

	// Rotating the master key keeps the chain checkable.
	next, _ := seal.NewKey()
	if _, err := s.RotateMasterKey(ctx, testMaster, next); err != nil {
		t.Fatal(err)
	}
	rotated := &PostgresStore{pool: s.pool}
	if _, err := rotated.UnlockSecrets(ctx, next, t0); err != nil {
		t.Fatal(err)
	}
	if c, err := rotated.VerifyAudit(ctx); err != nil || !c.OK || c.Checked != 3 {
		t.Fatalf("after rotating: %+v, %v", c, err)
	}
	s = rotated

	// Retention.
	if days, err := s.AuditRetention(ctx); err != nil || days != DefaultAuditRetentionDays {
		t.Fatalf("retention %d, %v", days, err)
	}
	if err := s.SetAuditRetention(ctx, 3); !errors.Is(err, ErrInvalid) {
		t.Errorf("3 days: %v", err)
	}
	if err := s.SetAuditRetention(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneAudit(ctx, t0.Add(10000*24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("kept for good, pruned %d, %v", n, err)
	}
	if err := s.SetAuditRetention(ctx, 30); err != nil {
		t.Fatal(err)
	}
	// Entries 1 and 2 are past 30 days; 3 is not.
	now := t0.Add(30*24*time.Hour + 90*time.Second)
	if n, err := s.PruneAudit(ctx, now); err != nil || n != 2 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	if got := list(AuditFilter{}); jsonOf(got) != "[4,3]" {
		t.Fatalf("after pruning: %v", got)
	}
	es, _ = s.ListAudit(ctx, AuditFilter{Action: "audit.prune"})
	if len(es) != 1 || string(es[0].Details) != `{"entries":2,"retention_days":30,"through":2}` {
		t.Fatalf("prune entry %+v", es)
	}
	if c, err := s.VerifyAudit(ctx); err != nil || !c.OK || c.From != 3 || c.Checked != 2 || c.Head != 4 {
		t.Fatalf("after pruning: %+v, %v", c, err)
	}
	if n, err := s.PruneAudit(ctx, now); err != nil || n != 0 {
		t.Fatalf("pruned again %d, %v", n, err)
	}

	// A store not unlocked writes nothing.
	if _, err := (&PostgresStore{pool: s.pool}).AppendAudit(ctx, AuditEntry{Action: "x"}); !errors.Is(err, ErrNoMasterKey) {
		t.Errorf("locked: %v", err)
	}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// What a request writes in its headers or query does not keep it out of the
// log: Postgres refuses NUL and bytes that are not UTF-8.
func TestAuditTakesAnyText(t *testing.T) {
	s := openStore(t)
	var encoding string
	if err := s.pool.QueryRow(ctx, "SHOW server_encoding").Scan(&encoding); err != nil || encoding != "UTF8" {
		t.Fatalf("the test database is %s (%v), which takes what one in production refuses: this needs UTF8", encoding, err)
	}
	const odd, kept = "a\xff\x00é", "a\ufffd\ufffdé"
	e, err := s.AppendAudit(ctx, AuditEntry{At: t0, ActorKind: ActorToken, ActorID: odd, Actor: odd, Token: odd, Address: odd, UserAgent: odd,
		Action: "service.put", Project: odd, Environment: odd, Target: odd, Status: 200, Details: json.RawMessage(`{"a":"\u0000"}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []string{e.ActorID, e.Actor, e.Token, e.Address, e.UserAgent, e.Project, e.Environment, e.Target} {
		if got != kept {
			t.Errorf("kept %q, want %q", got, kept)
		}
	}
	// A long one is cut between characters.
	if e, err = s.AppendAudit(ctx, AuditEntry{At: t0, Action: "service.put", UserAgent: "x" + strings.Repeat("é", 400)}); err != nil || e.UserAgent != "x"+strings.Repeat("é", 299) {
		t.Errorf("a long one: %q, %v", e.UserAgent, err)
	}
	if c, err := s.VerifyAudit(ctx); err != nil || !c.OK || c.Checked != 2 {
		t.Errorf("verify %+v, %v", c, err)
	}
}
