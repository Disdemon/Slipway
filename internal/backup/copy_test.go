package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCopyCommand(t *testing.T) {
	good := Source{Host: " 203.0.113.10 ", Port: 5432, Password: `p"w\ $(x)`}
	cmd, input, err := CopyCommand("postgres", good)
	if err != nil || input != "203.0.113.10\n5432\n\n"+good.Password+"\n\n" {
		t.Fatalf("%q %v", input, err)
	}
	if strings.Contains(strings.Join(cmd, " "), good.Password) {
		t.Error("the password is on the command line")
	}
	for name, s := range map[string]Source{
		"no host": {Port: 1}, "an option": {Host: "-x", Port: 1}, "a URL": {Host: "https://a.example.com", Port: 1}, "no port": {Host: "a"},
		"two lines": {Host: "a", Port: 1, Password: "a\nb"}, "a connection string": {Host: "a", Port: 1, Database: "host=b"},
	} {
		if _, _, err := CopyCommand("mysql", s); err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	if _, _, err := CopyCommand("garage", good); err == nil {
		t.Error("files are copied as a database")
	}
}

// shells are those here; the images have dash, bash and BusyBox's.
func shells(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, name := range []string{"sh", "dash"} {
		if _, err := exec.LookPath(name); err == nil {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		t.Skip("no sh here")
	}
	return out
}

func TestCopyScriptsParse(t *testing.T) {
	for _, sh := range shells(t) {
		for engine, script := range copies {
			if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil || strings.Contains(script, "%!") {
				t.Errorf("%s in %s: %v: %s", engine, sh, err, out)
			}
		}
	}
}

// pretend are stand-ins for the engines' tools. Each database is a file in
// $S/old or $S/new, and every line of $S/log is something that changed.
var pretend = map[string]string{
	"df":   `printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\nx %s 0 %s 0%% /\n' "$(cat "$S/disk")" "$(cat "$S/free")"`,
	"psql": psqlLike, "createdb": `for n; do :; done; : > "$S/new/$n"; echo "made $n" >> "$S/log"`,
	"dropdb":  `for n; do :; done; rm "$S/new/$n"; echo "dropped $n" >> "$S/log"`,
	"pg_dump": `while [ $# -gt 0 ]; do case $1 in -d) n=$2 ;; --file=*) f=${1#--file=} ;; esac; shift; done; [ "$n" != unreadable ] && cp "$S/old/$n" "$f"`,
	"pg_restore": `while [ $# -gt 0 ]; do case $1 in -d) n=$2 ;; esac; f=$1; shift; done
case $(cat "$f") in
  bad) echo "pg_restore: error: bad" >&2; exit 1 ;;
  busy*) if [ "$(cat "$S/tries" 2>/dev/null | wc -l)" -lt "$(cut -c5- "$f")" ]; then echo >> "$S/tries"; echo "ERROR:  deadlock detected" >&2; exit 1; fi ;;
esac; cp "$f" "$S/new/$n"; echo "loaded $n" >> "$S/log"`,
	"mysql": mysqlLike,
	"mysqldump": `for n; do case $n in --help) exit ;; --result-file=*) f=${n#--result-file=} ;; esac; done
[ "$n" != unreadable ] && cp "$S/old/$n" "$f"`,
}

const psqlLike = `old=; for a; do case $a in -h) old=1 ;; esac; q=$a; done
case $q in
  *datallowconn*) for f in "$S"/old/*; do case ${f##*/} in "odd one") echo "odd odd one" ;; template*) echo "template ${f##*/}" ;; *) echo "db ${f##*/}" ;; esac; done ;;
  *relkind*) cat "$S/in_postgres" ;;
  *pg_database_size*) echo 1048576 ;;
  *"count(*) FROM pg_database"*) n=${q#*datname = \'}; if [ -e "$S/new/${n%\'}" ]; then echo 1; else echo 0; fi ;;
  *pg_roles*) printf 'anna\nbob\n' ;;
  *pg_db_role_setting*) echo TimeZone ;;
esac`

const mysqlLike = `old=; q=; d=; while [ $# -gt 0 ]; do case $1 in --host=*) old=1 ;; -e) q=$2; shift ;; -D) shift ;; -*) ;; *) d=$1 ;; esac; shift; done
b=$(printf '\140')
case $q in
  '') if [ "$(cat | tee "$S/in")" = bad ]; then exit 1; fi; cp "$S/in" "$S/new/$d"; echo "loaded $d" >> "$S/log" ;;
  CREATE*) n=${q#*$b}; n=${n%%$b*}; : > "$S/new/$n"; echo "made $n" >> "$S/log" ;;
  DROP*) n=${q#*$b}; n=${n%%$b*}; rm "$S/new/$n"; echo "dropped $n" >> "$S/log" ;;
  *"REGEXP"*) for f in "$S"/old/*; do [ -e "$f" ] && echo "db ${f##*/}"; done; true ;;
  *data_length*) echo 1048576 ;;
  *log_bin*) echo 1 ;;
  *"COUNT(*)"*) n=${q#*schema_name = \'}; if [ -e "$S/new/${n%\'}" ]; then echo 1; else echo 0; fi ;;
  *COLLATE*) echo "utf8mb4 COLLATE utf8mb4_bin" ;;
  *mysql.user*) if [ -e "$S/blind" ]; then exit 1; fi; printf 'app\nanna\n' ;;
esac`

// copyRun runs a copy script with the stand-ins.
func copyRun(t *testing.T, sh, engine, database string, old map[string]string, files map[string]string) (code int, out string, log []string, dir string) {
	t.Helper()
	dir = t.TempDir()
	for _, d := range []string{"bin", "old", "new", "tmp"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range pretend {
		put("bin/"+name, "#!/bin/sh\n"+script+"\n", 0o755)
	}
	put("disk", "100000000", 0o600)
	put("free", "50000000", 0o600)
	put("in_postgres", "0\n", 0o600)
	put("new/app", "before", 0o600)
	for name, content := range old {
		put("old/"+name, content, 0o600)
	}
	for name, content := range files {
		put(name, content, 0o600)
	}
	command, input, err := CopyCommand(engine, Source{Host: "old", Port: 1, Database: database})
	if err != nil {
		t.Fatal(err)
	}
	// The shell itself turns the folder into a path of its own kind.
	c := exec.Command(sh, "-c", `cd "$1" && S=$(pwd) && export S TMPDIR="$S/tmp" PATH="$S/bin:$PATH" && shift && exec "$@"`, "sh", dir, sh, "-c", command[2])
	c.Env = append(os.Environ(), "POSTGRES_USER=app", "POSTGRES_DB=app", "POSTGRES_PASSWORD=s3cret", "MYSQL_USER=app", "MYSQL_DATABASE=app", "MYSQL_ROOT_PASSWORD=s3cret")
	c.Stdin = strings.NewReader(input)
	b, err := c.CombinedOutput()
	if c.ProcessState == nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "tmp", "*")); len(left) != 0 && files["tmp/dokforge-copy.lock"] == "" {
		t.Errorf("left behind: %v", left)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "log")); err == nil {
		log = strings.Fields(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(string(b)), " ", ":"), "\n", " "))
	}
	return c.ProcessState.ExitCode(), string(b), log, dir
}

func TestCopyEveryDatabase(t *testing.T) {
	for _, sh := range shells(t) {
		for _, engine := range []string{"postgres", "mysql"} {
			t.Run(sh+"/"+engine, func(t *testing.T) {
				check := func(what string, code, want int, out string, log, wantLog []string, words ...string) {
					t.Helper()
					notes, rest := CopySaid(out)
					all := strings.Join(notes, "\n") + "\n" + rest
					if code != want || !slices.Equal(log, wantLog) {
						t.Errorf("%s: exit %d, did %v, said:\n%s", what, code, log, out)
					}
					for _, w := range words {
						if !strings.Contains(all, w) {
							t.Errorf("%s: no %q in:\n%s", what, w, all)
						}
					}
					if strings.Contains(out, "s3cret") {
						t.Errorf("%s: the password is in:\n%s", what, out)
					}
				}
				old := map[string]string{"app": "one", "shop-2": "two", "stats": "three"}
				code, out, log, dir := copyRun(t, sh, engine, "", old, map[string]string{"new/stats": "before"})
				check("all", code, 0, out, log, []string{"loaded:app", "made:shop-2", "loaded:shop-2", "loaded:stats"}, "came along too: shop-2, stats.", "did not come along, nor what they may do: anna")
				for n, want := range old {
					if b, err := os.ReadFile(filepath.Join(dir, "new", n)); err != nil || string(b) != want {
						t.Errorf("%s has %q, %v", n, b, err)
					}
				}

				code, out, log, _ = copyRun(t, sh, engine, "app", old, nil)
				check("one by name", code, 0, out, log, []string{"loaded:app"}, "others, which stay there: shop-2, stats.")

				code, out, log, _ = copyRun(t, sh, engine, "", map[string]string{"app": "one", "broken": "bad", "unreadable": "x", "stats": "three"}, nil)
				check("some fail", code, CopyIncomplete, out, log, []string{"loaded:app", "made:broken", "dropped:broken", "made:stats", "loaded:stats"},
					"still only on the old server: unreadable, broken.", "came along too: stats.")

				code, out, log, _ = copyRun(t, sh, engine, "", map[string]string{"app": "bad", "stats": "three"}, nil)
				check("the main one fails", code, CopyUnwritten, out, log, nil)

				code, out, log, _ = copyRun(t, sh, engine, "", old, map[string]string{"free": "5002000"})
				check("no room", code, CopyNoRoom, out, log, nil, "has 4.8 GB free, and 4.8 GB of it has to stay free")
				code, out, log, _ = copyRun(t, sh, engine, "", old, map[string]string{"free": "2100000", "disk": "10000000"})
				check("a small disk", code, CopyNoRoom, out, log, nil, "2.0 GB of it has to stay free")
			})
		}
		t.Run(sh+"/postgres only", func(t *testing.T) {
			old := map[string]string{"app": "one", "postgres": "x", "odd one": "y"}
			code, out, log, _ := copyRun(t, sh, "postgres", "", old, map[string]string{"new/postgres": ""})
			if notes, _ := CopySaid(out); code != CopyIncomplete || !slices.Equal(log, []string{"loaded:app"}) || !strings.Contains(strings.Join(notes, " "), "cannot copy them: odd one.") ||
				!strings.Contains(strings.Join(notes, " "), "did not come along: TimeZone.") {
				t.Errorf("exit %d, %v:\n%s", code, log, out)
			}
			// It and an app waited for each other: it is tried again, and not
			// for ever.
			for times, want := range map[string]int{"busy2": 0, "busy9": CopyUnwritten} {
				if code, out, _, _ := copyRun(t, sh, "postgres", "", map[string]string{"app": times}, nil); code != want || strings.Count(out, "deadlock") != min(3, int(times[4]-'0')) {
					t.Errorf("%s: exit %d:\n%s", times, code, out)
				}
			}
			// Someone may have kept tables in the engine's own.
			if code, out, log, _ := copyRun(t, sh, "postgres", "", map[string]string{"app": "one", "postgres": "x", "template_gis": "y"}, map[string]string{"new/postgres": "", "in_postgres": "3\n"}); code != 0 || !strings.Contains(out, "dokforge-copy: templates template_gis\n") ||
				!slices.Equal(log, []string{"loaded:app", "loaded:postgres"}) {
				t.Errorf("exit %d, %v:\n%s", code, log, out)
			}
		})
		t.Run(sh+"/mysql only", func(t *testing.T) {
			// Nobody named a main database there.
			code, out, log, _ := copyRun(t, sh, "mysql", "", map[string]string{"stats": "three"}, map[string]string{"blind": "1"})
			if code != 0 || !slices.Equal(log, []string{"made:stats", "loaded:stats"}) || !strings.Contains(out, "dokforge-copy: blind") {
				t.Errorf("exit %d, %v:\n%s", code, log, out)
			}
			if code, out, log, _ := copyRun(t, sh, "mysql", "", nil, nil); code != CopyUnread || log != nil {
				t.Errorf("nothing there: exit %d, %v:\n%s", code, log, out)
			}
		})
	}
}

// A copy goes on when whoever started it is gone.
func TestCopyOneAtATime(t *testing.T) {
	for _, sh := range shells(t) {
		other := exec.Command(sh, "-c", "echo $$; sleep 30; : dokforge-copy")
		out, err := other.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 20)
		n, _ := out.Read(b)
		pid := strings.TrimSpace(string(b[:n]))
		old := map[string]string{"app": "one"}
		code, said, log, _ := copyRun(t, sh, "postgres", "", old, map[string]string{"tmp/dokforge-copy.lock": pid + "\n"})
		if code != CopyBusy || log != nil {
			t.Errorf("%s beside another: exit %d, %v:\n%s", sh, code, log, said)
		}
		_ = other.Process.Kill()
		_ = other.Wait()
		// The lock of one that is gone holds nobody up.
		if code, said, log, dir := copyRun(t, sh, "postgres", "", old, map[string]string{"tmp/dokforge-copy.lock": "999999\n"}); code != 0 || !slices.Equal(log, []string{"loaded:app"}) {
			t.Errorf("%s after another: exit %d, %v:\n%s", sh, code, log, said)
		} else if left, _ := filepath.Glob(filepath.Join(dir, "tmp", "*")); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}
	}
}
