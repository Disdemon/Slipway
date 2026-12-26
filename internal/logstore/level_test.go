package logstore

import (
	"strings"
	"testing"
	"time"
)

func TestLevelOf(t *testing.T) {
	for line, want := range map[string]string{
		`{"level":"error","msg":"payment failed"}`:     LevelError,
		`{"time":1,"level": 50,"msg":"x"}`:             LevelError,
		`{"level":30,"msg":"error"}`:                   "",
		`{"severity":"WARNING"}`:                       LevelWarn,
		`time=2026-12-25T10:00:00Z level=warn msg="a"`: LevelWarn,
		`level=info msg="error"`:                       "",
		`[ERROR] no`:                                   LevelError,
		`2026-12-25 10:00:00,123 ERROR no`:             LevelError,
		`2026-12-25T10:00:00.000Z [warn] low`:          LevelWarn,
		`TypeError: x is not a function`:               LevelError,
		`Uncaught Exception: no`:                       LevelError,
		`java.lang.IllegalStateException: no`:          "",
		`GET /error 200`:                               "",
		`Errors: 0`:                                    "",
		`error: no space left`:                         LevelError,
		`panic: runtime error`:                         LevelError,
		`sea level: error in tide`:                     LevelError,
		`sublevel=error`:                               "",
		`level`:                                        "",
		``:                                             "",
	} {
		if got := LevelOf(Entry{Stream: Stdout, Line: line}); got != want {
			t.Errorf("%q: %q, not %q", line, got, want)
		}
	}
	for line, want := range map[string]string{`{"status":503}`: LevelError, `{"status":404}`: LevelWarn, `{"status":200}`: "", `x`: ""} {
		if got := LevelOf(Entry{Stream: HTTP, Line: line}); got != want {
			t.Errorf("request %q: %q, not %q", line, got, want)
		}
	}
}

func TestFields(t *testing.T) {
	obj, ok := Fields(`level=info msg="sent order mails" count=12 note="a \"b\"" empty=`)
	if !ok || obj["msg"] != "sent order mails" || obj["count"] != "12" || obj["note"] != `a "b"` || obj["empty"] != "" {
		t.Errorf("logfmt: %v %v", obj, ok)
	}
	if obj, ok := Fields(` {"a":{"b":2}}`); !ok || obj["a"] == nil {
		t.Errorf("json: %v", obj)
	}
	for _, no := range []string{"", "ready", "GET /?a=1 200", "a=1", `a=1 b="2`, "listening on port=80 host=x", "=1 b=2"} {
		if obj, ok := Fields(no); ok {
			t.Errorf("%q has fields %v", no, obj)
		}
	}
	if !(Filter{Field: "count", Op: ">", Value: "9"}).Match(obj) {
		t.Error("a number of a logfmt line is not compared")
	}
}

func BenchmarkLevelOf(b *testing.B) {
	e := Entry{Stream: Stdout, Time: time.Now(), Line: strings.Repeat("GET /products/linen-shirt 200 in 21ms ", 4)}
	for b.Loop() {
		LevelOf(e)
	}
}
