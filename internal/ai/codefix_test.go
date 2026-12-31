package ai

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func use(t *testing.T, w *Workspace, tool string, in any) (string, error) {
	t.Helper()
	raw, _ := json.Marshal(in)
	for _, c := range w.Tools() {
		if c.Name == tool {
			if !json.Valid(c.Schema) {
				t.Fatalf("the schema of %s is not JSON", tool)
			}
			return c.Call(context.Background(), raw)
		}
	}
	t.Fatalf("no tool %s", tool)
	return "", nil
}

type args map[string]any

func TestWorkspace(t *testing.T) {
	red := NewRedactor([]string{"k-9f8e7d6c5b4a"})
	var did []string
	w := NewWorkspace(map[string]CodeFile{
		"src/worker.js":      {Text: "const size = 5000\nsend(size)\nsend(size)\nconst key = 'k-9f8e7d6c5b4a'\n", Executable: true},
		"src/win.txt":        {Text: "one\r\ntwo\r\n"},
		"logo.png":           {Unread: "binary"},
		".env":               {Text: "PASSWORD=hunter2hunter2"},
		".env.example":       {Text: "PASSWORD="},
		"package-lock.json":  {Text: "{}"},
		"node_modules/a.js":  {Text: "size"},
		".github/ci.yml":     {Text: "on: push"},
		"apps/x/Jenkinsfile": {Text: "node {}"},
	}, red.RedactCode, func(s string) { did = append(did, s) })

	if out, err := use(t, w, "list_files", args{"path": ""}); err != nil || !strings.Contains(out, "src/worker.js") || strings.Contains(out, "node_modules") {
		t.Fatalf("list %q %v", out, err)
	}
	if out, err := use(t, w, "search_code", args{"pattern": `size`, "path": ""}); err != nil || strings.Count(out, "\n") != 3 || !strings.Contains(out, "src/worker.js:1: const size = 5000") {
		t.Fatalf("search %q %v", out, err)
	}
	if out, _ := use(t, w, "search_code", args{"pattern": `hunter2`, "path": ""}); out != "No match." {
		t.Fatalf("a search looked into .env: %q", out)
	}
	out, err := use(t, w, "read_file", args{"path": "src/worker.js", "from_line": 1, "lines": 0})
	if err != nil || strings.Contains(out, "k-9f8e") || !strings.Contains(out, "[secret]") || did[len(did)-1] != "Reading src/worker.js" {
		t.Fatalf("read %q %v %v", out, err, did)
	}

	for name, bad := range map[string]struct {
		tool string
		in   args
		say  string
	}{
		"secrets":         {"read_file", args{"path": ".env", "from_line": 1, "lines": 0}, "may hold secrets"},
		"binary":          {"read_file", args{"path": "logo.png", "from_line": 1, "lines": 0}, "binary"},
		"missing":         {"read_file", args{"path": "nope.js", "from_line": 1, "lines": 0}, "no file"},
		"past the end":    {"read_file", args{"path": "src/win.txt", "from_line": 9, "lines": 0}, "2 lines"},
		"CI":              {"edit_file", args{"path": ".github/ci.yml", "old": "push", "new": "pull_request"}, "off limits"},
		"CI in a folder":  {"edit_file", args{"path": "apps/x/Jenkinsfile", "old": "{}", "new": "{ sh 'x' }"}, "off limits"},
		"new CI":          {"create_file", args{"path": ".github/workflows/x.yml", "text": "on: push"}, "off limits"},
		"new secrets":     {"create_file", args{"path": ".env.production", "text": "A=b"}, "off limits"},
		"outside":         {"create_file", args{"path": "../x", "text": "a"}, "not a path"},
		"outside, inside": {"create_file", args{"path": "a/../../x", "text": "a"}, "not a path"},
		"absolute":        {"create_file", args{"path": "/etc/passwd", "text": "a"}, "not a path"},
		"exists":          {"create_file", args{"path": "src/win.txt", "text": "a"}, "exists"},
		"lock file":       {"edit_file", args{"path": "package-lock.json", "old": "{}", "new": "{ }"}, "written by a tool"},
		"twice":           {"edit_file", args{"path": "src/worker.js", "old": "send(size)", "new": "x"}, "more than once"},
		"not there":       {"edit_file", args{"path": "src/worker.js", "old": "const key = '[secret]'", "new": "x"}, "is not in"},
		"a removed mark":  {"edit_file", args{"path": "src/worker.js", "old": "size = 5000", "new": "size = '[redacted]'"}, "stands for something"},
		"a new key":       {"edit_file", args{"path": "src/worker.js", "old": "size = 5000", "new": "size = 50, apiKey = 'a8f7d6e5c4b3a2f1'"}, "looks like a password"},
		"hidden order":    {"edit_file", args{"path": "src/worker.js", "old": "size = 5000", "new": "size = 5 // \u202e} 0"}, "invisible"},
		"nothing yet":     {"propose", args{"title": "a", "summary": "b", "description": "c"}, "not changed anything"},
	} {
		if out, err := use(t, w, bad.tool, bad.in); err == nil || !strings.Contains(err.Error(), bad.say) {
			t.Errorf("%s: %q %v", name, out, err)
		}
	}

	for _, e := range []args{
		{"path": "src/worker.js", "old": "size = 5000", "new": "size = 50"},
		{"path": "src/win.txt", "old": "one\ntwo", "new": "one\n1.5\ntwo"},
	} {
		if _, err := use(t, w, "edit_file", e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := use(t, w, "create_file", args{"path": "test/worker.js", "text": "ok\n"}); err != nil {
		t.Fatal(err)
	}
	// An edit taken back is no change.
	_, _ = use(t, w, "edit_file", args{"path": ".env.example", "old": "PASSWORD=", "new": "X="})
	_, _ = use(t, w, "edit_file", args{"path": ".env.example", "old": "X=", "new": "PASSWORD="})
	if w.Proposal() != nil {
		t.Fatal("a proposal before there is one")
	}
	if _, err := use(t, w, "propose", args{"title": "Send  mails\nin batches of 50", "summary": "Smaller batches.", "description": "It ran out of memory."}); err != nil {
		t.Fatal(err)
	}
	if p := w.Proposal(); p == nil || p.Title != "Send mails in batches of 50" {
		t.Fatalf("proposal %+v", p)
	}
	if got := strings.Join(w.Seen(), " "); got != "src/worker.js" {
		t.Errorf("seen %s", got)
	}
	edits := w.Edits()
	if len(edits) != 3 {
		t.Fatalf("edits %+v", edits)
	}
	win, worker, test := edits[0], edits[1], edits[2]
	if win.Text != "one\r\n1.5\r\ntwo\r\n" || win.Added != 1 || win.Removed != 0 {
		t.Errorf("line ends: %+v", win)
	}
	if strings.Contains(worker.Diff, "k-9f8e") || !strings.Contains(worker.Diff, "[secret]") {
		t.Errorf("the change shows a secret: %s", worker.Diff)
	}
	if !worker.Executable || worker.Created || worker.Added != 1 || worker.Removed != 1 || !strings.Contains(worker.Text, "k-9f8e7d6c5b4a") ||
		!strings.Contains(worker.Diff, "-const size = 5000\n+const size = 50\n") {
		t.Errorf("worker: %+v", worker)
	}
	if !test.Created || !strings.HasPrefix(test.Diff, "--- /dev/null\n") || test.Added != 1 {
		t.Errorf("new file: %+v", test)
	}
}

func TestWorkspaceBudget(t *testing.T) {
	big := strings.Repeat(strings.Repeat("x", 78)+"\n", 590)
	w := NewWorkspace(map[string]CodeFile{"a.txt": {Text: big}}, func(s string) string { return s }, nil)
	for range 100 {
		if _, err := use(t, w, "read_file", args{"path": "a.txt", "from_line": 1, "lines": 0}); err != nil {
			if !strings.Contains(err.Error(), "as much code") {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("no end to reading")
}

func TestRedactCode(t *testing.T) {
	r := NewRedactor([]string{"s3cr3t-value"})
	for in, want := range map[string]string{
		`password: req.body.password,`:               `password: req.body.password,`,
		`const token = getToken(user)`:               `const token = getToken(user)`,
		`apiKey: "a8f7d6e5c4b3a2f1"`:                 `apiKey: "[redacted]"`,
		`password := os.Getenv("PASSWORD")`:          `password := os.Getenv("PASSWORD")`,
		`url = "postgres://app:s3cr3t-value@db/app"`: `url = "postgres://app:[redacted]@db/app"`,
		`key = "ghs_12345_eyJhbGciOi.eyJpc3Mi.c2ln"`: `key = "[redacted]"`,
	} {
		if got := r.RedactCode(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}
