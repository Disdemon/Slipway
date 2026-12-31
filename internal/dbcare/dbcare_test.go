package dbcare

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestLoginNames(t *testing.T) {
	for in, want := range map[string]string{"anna": "anna_readonly", " Reports_2 ": "reports_2_readonly", "anna_readonly": "anna_readonly",
		"": "", "2x": "", "a-b": "", "a'b": "", strings.Repeat("a", 23): ""} {
		got, err := LoginName(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("LoginName(%q) = %q, %v", in, got, err)
		}
	}
	got := ParseLogins("anna_readonly\r\napp\nroot\nmysql.sys\n\nother\n", "app")
	if want := []Login{{"anna_readonly", true}, {"other", false}}; !slices.Equal(got, want) {
		t.Errorf("logins %v, not %v", got, want)
	}
}

// Every script has to be one that the shell reads, and no password may be
// where a list of processes shows it.
func TestScripts(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh here")
	}
	const secret = `s'3c\ret`
	for _, engine := range []string{"postgres", "mysql", "mariadb", "mongodb", "redis"} {
		secrets := map[string]string{"POSTGRES_PASSWORD": secret, "MYSQL_PASSWORD": secret, "MYSQL_ROOT_PASSWORD": secret,
			"MARIADB_PASSWORD": secret, "MARIADB_ROOT_PASSWORD": secret, "MONGO_INITDB_ROOT_PASSWORD": secret}
		var all []Command
		if c, ok := SetPasswords(engine, "app", secrets); ok {
			all = append(all, c, SignedIn(c, secrets))
		}
		if HasLogins(engine) {
			all = append(all, ListLogins(engine), AddLogin(engine, "app", "anna_readonly", secret), RemoveLogin(engine, "anna_readonly"))
		}
		if CanUpgrade(engine) {
			all = append(all, Pause(engine), Resume(engine), Writes(engine), Copy(engine, "db.internal", 5432))
		}
		for _, c := range all {
			if out, err := exec.Command(sh, "-n", "-c", c.Args[2]).CombinedOutput(); err != nil {
				t.Errorf("%s: %v: %s\n%s", engine, err, out, c.Args[2])
			}
			if line := strings.Join(c.Args, " "); strings.Contains(line, secret) || strings.Contains(line, "%!") {
				t.Errorf("%s: %s", engine, line)
			}
		}
	}
	if HasLogins("redis") || CanUpgrade("mongodb") || CanUpgrade("garage") {
		t.Error("offers what does not work")
	}
	if got := ParseWrites("SET\nwrites 42\n"); got != "42" {
		t.Errorf("writes %q", got)
	}
}
