package dbdata

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	osexec "os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/pgtest"
)

func TestSplit(t *testing.T) {
	for _, c := range []struct {
		sql  string
		my   bool
		want []string
	}{
		{sql: "select 1", want: []string{"select 1"}},
		{sql: " select 1 ; ; select 2;\n", want: []string{"select 1", "select 2"}},
		{sql: "select ';', 'it''s; ok'; select 2", want: []string{"select ';', 'it''s; ok'", "select 2"}},
		{sql: `select ";" from "a;b"`, want: []string{`select ";" from "a;b"`}},
		{sql: "select 1 -- a; b\n; select 2 /* ; */", want: []string{"select 1 -- a; b", "select 2 /* ; */"}},
		{sql: "-- only a comment; here\n", want: nil},
		{sql: "/* a /* b; */ c; */ select 1", want: []string{"/* a /* b; */ c; */ select 1"}},
		{sql: "do $$ begin perform 1; end $$; select $1x$a;$1x$", want: nil},
		{sql: "do $x$ begin perform 1; end $x$; select 2", want: []string{"do $x$ begin perform 1; end $x$", "select 2"}},
		{sql: `select E'a\'; b'; select 'a\'; select 3`, want: []string{`select E'a\'; b'`, `select 'a\'`, "select 3"}},
		{sql: `select 'a\'; b'; select 2`, my: true, want: []string{`select 'a\'; b'`, "select 2"}},
		{sql: "select 1 # a; b\n; select `;`", my: true, want: []string{"select 1 # a; b", "select `;`"}},
		{sql: "select 5--1; select 2", my: true, want: []string{"select 5--1", "select 2"}},
		// Refused.
		{sql: `\! rm -rf /`}, {sql: "select 1 \\g /tmp/x"}, {sql: "select 'open"}, {sql: "select /* open"}, {sql: "  ;; "}, {sql: "select 1\x00"},
	} {
		got, err := split(c.sql, c.my)
		if c.want == nil {
			if !errors.Is(err, ErrInvalid) && !strings.Contains(c.sql, "$$") {
				t.Errorf("%q: %q, %v; want it refused", c.sql, got, err)
			}
			continue
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, %v; want %q", c.sql, got, err, c.want)
		}
	}
}

// answer is what the wrapper prints around a client's output.
func answer(cmd []string, stdout string, code int, stderr string) string {
	return fmt.Sprintf("%s\n%s %d\n%s", stdout, cmd[4], code, stderr)
}

// TestWrapper runs the wrapper in a real shell, with a client that takes no
// notice of a closed pipe, as MySQL's does.
func TestWrapper(t *testing.T) {
	ran := false
	for _, sh := range []string{"sh", "dash"} {
		path, err := osexec.LookPath(sh)
		if err != nil {
			continue
		}
		ran = true
		t.Run(sh, func(t *testing.T) {
			run := func(ctx context.Context, cmd []string, input string) (string, error) {
				c := osexec.CommandContext(ctx, path, cmd[1:]...)
				c.Stdin = strings.NewReader(input)
				out, err := c.Output()
				return string(out), err
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			out, err := exec(ctx, run, "exec cat", "hello")
			if err != nil || out.text != "hello" || out.cut {
				t.Fatalf("got %+v, %v", out, err)
			}
			var e *Error
			if _, err = exec(ctx, run, "echo no such table >&2; exit 3", ""); !errors.As(err, &e) || e.Message != "no such table" {
				t.Fatalf("a failure: %v", err)
			}
			out, err = exec(ctx, run, `trap '' PIPE; exec sh -c 'l=$(head -c 60000 /dev/zero | tr "\\0" x); while :; do echo "$l"; done'`, "")
			if err != nil || !out.cut || len(out.text) != maxOutput {
				t.Fatalf("too much: %d bytes, cut %v, %v", len(out.text), out.cut, err)
			}
		})
	}
	if !ran {
		t.Skip("no shell here")
	}
}

func TestMySQLAnswers(t *testing.T) {
	var sent string
	reply := func(stdout string) Run {
		return func(_ context.Context, cmd []string, input string) (string, error) {
			sent = input
			mark := regexp.MustCompile("AS `(dokforge\\w+)`").FindStringSubmatch(input)[1]
			return answer(cmd, strings.ReplaceAll(stdout, "MARK", mark), 0, ""), nil
		}
	}
	counted := func(n string) string {
		return `<?xml version="1.0"?>
<resultset statement="SELECT ROW_COUNT() AS MARK" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <row>
	<field name="MARK">` + n + `</field>
  </row>
</resultset>
`
	}
	out := `<?xml version="1.0"?>

<resultset statement="select * from pets
" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <row>
	<field name="id">1</field>
	<field name="name">a &lt;b&gt; &amp; "c"` + "\x01\xff" + `</field>
	<field name="born" xsi:nil="true" />
  </row>
  <row>
	<field name="id">2</field>
	<field name="name"></field>
	<field name="born">2020-01-01</field>
  </row>
</resultset>
` + counted("-1") + counted("3")
	res, err := Query(context.Background(), reply(out), "mysql", "select * from pets; update pets set born = now()", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sent, "READ ONLY") || !strings.Contains(sent, "max_execution_time") {
		t.Errorf("sent %s", sent)
	}
	if len(res) != 2 || !slices.Equal(res[0].Columns, []string{"id", "name", "born"}) || len(res[0].Rows) != 2 || res[0].Affected != nil {
		t.Fatalf("%+v", res)
	}
	if r := res[0].Rows[0]; *r[1] != "a <b> & \"c\"\uFFFD\uFFFD" || r[2] != nil {
		t.Errorf("row %q %v", *r[1], r[2])
	}
	if r := res[0].Rows[1]; r[1] == nil || *r[1] != "" {
		t.Errorf("an empty text is not NULL: %v", r[1])
	}
	if res[1].Affected == nil || *res[1].Affected != 3 {
		t.Errorf("affected %+v", res[1])
	}
	if _, err := Query(context.Background(), reply(counted("0")), "mariadb", "select 1", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent, "TRANSACTION READ ONLY") || !strings.Contains(sent, "max_statement_time") {
		t.Errorf("sent %s", sent)
	}

	// Cut in the middle of a row: the whole rows are kept.
	cutAt := strings.Index(out, "<field name=\"id\">2") + 5
	long := out[:cutAt]
	got, err := readXML(output{text: long, cut: true}, "MARK", []string{"select * from pets"})
	if err != nil || len(got) != 1 || !got[0].Truncated {
		t.Errorf("cut: %+v, %v", got, err)
	}

	if _, err := Query(context.Background(), reply(""), "mysql", "source /etc/passwd", false); !errors.Is(err, ErrInvalid) {
		t.Errorf("a client's command: %v", err)
	}
	if v, err := my.value(Column{Name: "id", Type: "bigint unsigned"}, "1 OR 1=1"); err == nil {
		t.Errorf("a number: %s", v)
	}
	if v, err := my.value(Column{Name: "name", Type: "varchar(20)"}, `x' OR '1`); err != nil || v != "CONVERT(X'7827204f52202731' USING utf8mb4)" {
		t.Errorf("text: %s, %v", v, err)
	}

	failing := func(_ context.Context, cmd []string, _ string) (string, error) {
		return answer(cmd, "", 1, "ERROR 1146 (42S02) at line 5: Table 'app.x' doesn't exist\n"), nil
	}
	var e *Error
	if _, err := Query(context.Background(), failing, "mysql", "select * from x", false); !errors.As(err, &e) || e.Message != "ERROR 1146 (42S02): Table 'app.x' doesn't exist" {
		t.Errorf("failure: %v", err)
	}
}

func TestRedisPage(t *testing.T) {
	var cmd []string
	run := func(text string) Run {
		return func(_ context.Context, c []string, _ string) (string, error) {
			cmd = c
			return answer(c, text, 0, ""), nil
		}
	}
	p, err := Rows(context.Background(), run(`{"cursor":"12","total":70,"keys":[["user:1","string",-1,2,"hi"],["jobs","list",90000,1,"[\"a\"]"],["cart","hash",-1,1,"[\"name\",\"Ana \\\"A\\\"\"]"]]}`), "redis",
		PageRequest{Table: "db0", Filter: &Filter{Value: "user"}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Next != "12" || p.Total != nil || p.Editable || len(p.Rows) != 3 || *p.Rows[2][4] != `{"name": "Ana \"A\""}` || p.Rows[0][2] != nil || *p.Rows[1][2] != "1m30s" || *p.Rows[1][4] != `["a"]` {
		t.Errorf("%+v", p)
	}
	if !slices.Contains(cmd, "*user*") {
		t.Errorf("command %q", cmd[5:])
	}
	// Lua writes an empty list as an object.
	if p, err = Rows(context.Background(), run(`{"cursor":"0","total":0,"keys":{}}`), "redis", PageRequest{Table: "db0"}); err != nil || len(p.Rows) != 0 || p.Rows == nil || p.Next != "" {
		t.Errorf("empty: %+v, %v", p, err)
	}
	var e *Error
	if _, err = Rows(context.Background(), run("NOAUTH Authentication required."), "redis", PageRequest{Table: "db0"}); !errors.As(err, &e) || !strings.HasPrefix(e.Message, "NOAUTH") {
		t.Errorf("refused: %v", err)
	}
	if _, err = Query(context.Background(), nil, "redis", "FLUSHALL", true); !errors.Is(err, ErrInvalid) {
		t.Errorf("query: %v", err)
	}
}

func TestMain(m *testing.M) { pgtest.Main(m) }

var psqlPart = regexp.MustCompile(`(?s)(.*?)\n;\n\\echo (\w+) :ROW_COUNT\n`)

// fakePsql does what psql does with the input postgres.run writes, over a
// connection to a test's PostgreSQL.
func fakePsql(conn *pgx.Conn) Run {
	return func(ctx context.Context, cmd []string, input string) (string, error) {
		null, mode := cmd[5], "off"
		if strings.Contains(cmd[6], "default_transaction_read_only=on") {
			mode = "on"
		}
		if _, err := conn.Exec(ctx, "SET default_transaction_read_only = "+mode); err != nil {
			return "", err
		}
		var out strings.Builder
		for _, part := range psqlPart.FindAllStringSubmatch(input, -1) {
			mrr := conn.PgConn().Exec(ctx, part[1])
			var affected int64
			for mrr.NextResult() {
				rr := mrr.ResultReader()
				w := csv.NewWriter(&out)
				if fields := rr.FieldDescriptions(); len(fields) > 0 {
					rec := make([]string, len(fields))
					for i, f := range fields {
						rec[i] = f.Name
					}
					_ = w.Write(rec)
					for rr.NextRow() {
						for i, v := range rr.Values() {
							if rec[i] = string(v); v == nil {
								rec[i] = null
							}
						}
						_ = w.Write(rec)
					}
				}
				w.Flush()
				tag, _ := rr.Close()
				affected = tag.RowsAffected()
			}
			if err := mrr.Close(); err != nil {
				return answer(cmd, out.String(), 3, "ERROR:  "+err.Error()+"\n"), nil
			}
			fmt.Fprintf(&out, "%s %d\n", part[2], affected)
		}
		return answer(cmd, out.String(), 0, ""), nil
	}
}

func TestPostgres(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	// Windows makes the test's own database in another encoding.
	if _, err := conn.Exec(ctx, "CREATE DATABASE utf8 ENCODING 'UTF8' LOCALE 'C' TEMPLATE template0"); err != nil {
		t.Fatal(err)
	}
	cfg := conn.Config().Copy()
	cfg.Database = "utf8"
	db, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		db.Close(ctx)
		_, _ = conn.Exec(ctx, "DROP DATABASE utf8")
	}()
	sqlScenario(t, fakePsql(db), "postgres")
}

func ptr(s string) *string { return &s }

// sqlScenario works through a SQL database the way the Data tab does. Names
// and values are the awkward kind.
func sqlScenario(t *testing.T, run Run, engine string) {
	t.Helper()
	ctx := context.Background()
	quote, blob, serial := "`", "BLOB", "BIGINT AUTO_INCREMENT PRIMARY KEY"
	if engine == "postgres" {
		quote, blob, serial = `"`, "BYTEA", "BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY"
	}
	q := func(s string) string { return strings.ReplaceAll(s, "~", quote) }
	must := func(sql string, write bool) []Result {
		t.Helper()
		res, err := Query(ctx, run, engine, sql, write)
		if err != nil {
			t.Fatalf("%.80s: %v", sql, err)
		}
		return res
	}
	var dbErr *Error

	// Nothing changes unless asked to.
	if _, err := Query(ctx, run, engine, "CREATE TABLE nope (id INT)", false); !errors.As(err, &dbErr) || !strings.Contains(strings.ToLower(err.Error()), "read") {
		t.Fatalf("a write while reading: %v", err)
	}
	must(q(`CREATE TABLE ~Pet's~ (~id~ `+serial+`, ~the name~ VARCHAR(100) NOT NULL, ~born~ DATE, ~notes~ TEXT, ~photo~ `+blob+`);
		CREATE TABLE loose (a INT, b TEXT); CREATE VIEW named AS SELECT ~the name~ FROM ~Pet's~`), true)
	pets := "Pet's"

	insert := func(v map[string]*string) error {
		return ChangeRow(ctx, run, engine, Change{Table: pets, Action: "insert", Values: v})
	}
	awkward := "it's \"a\"; -- <b> \\' ${{x.Y}}, :id\nsecond line é 🐕"
	if err := insert(map[string]*string{"the name": &awkward, "born": ptr("2020-02-29"), "notes": nil}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	long := strings.Repeat("é", maxCell+500)
	if err := insert(map[string]*string{"the name": ptr("Rex_100%"), "notes": &long, "id": ptr("9007199254740993")}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := insert(map[string]*string{"the name": ptr("neighbour"), "notes": ptr(""), "id": ptr("9007199254740992")}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := insert(map[string]*string{"born": ptr("2020-01-01")}); !errors.As(err, &dbErr) {
		t.Errorf("a row without its name: %v", err)
	}
	if err := insert(map[string]*string{"photo": ptr("x"), "the name": ptr("x")}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bytes as text: %v", err)
	}

	tables, err := Tables(ctx, run, engine)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	schema := ""
	for _, tb := range tables {
		kinds[tb.Name] = tb.Kind
		schema = tb.Schema
	}
	if len(kinds) != 3 || kinds[pets] != "table" || kinds["named"] != "view" {
		t.Errorf("tables %+v", tables)
	}

	page := func(r PageRequest) Page {
		t.Helper()
		r.Schema = schema
		if r.Table == "" {
			r.Table = pets
		}
		p, err := Rows(ctx, run, engine, r)
		if err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
		return p
	}
	p := page(PageRequest{})
	if len(p.Rows) != 3 || !p.Editable || *p.Total != 3 || p.More || p.Next != "" || len(p.Columns) != 5 {
		t.Fatalf("page %+v", p)
	}
	if c := p.Columns[0]; !c.Key || c.Nullable || !c.Default {
		t.Errorf("id %+v", c)
	}
	if c := p.Columns[1]; c.Key || c.Nullable || c.Default || c.ReadOnly {
		t.Errorf("name %+v", c)
	}
	if !p.Columns[4].ReadOnly || !p.Columns[2].Nullable {
		t.Errorf("columns %+v", p.Columns)
	}
	if r := p.Rows[0]; *r[1] != awkward || *r[2] != "2020-02-29" || r[3] != nil {
		t.Errorf("row %q", *r[1])
	}
	// In the order of the key: its neighbour, then the long one.
	if r := p.Rows[1]; *r[0] != "9007199254740992" || r[3] == nil || *r[3] != "" {
		t.Errorf("an empty text: %v", r[3])
	}
	if len(p.Cut) != 1 || p.Cut[0] != [2]int{2, 3} || len([]rune(*p.Rows[2][3])) != maxCell {
		t.Errorf("cut %v", p.Cut)
	}
	for _, f := range []struct {
		f    Filter
		want int
	}{
		{Filter{"the name", "eq", awkward}, 1}, {Filter{"the name", "ne", "neighbour"}, 2}, {Filter{"the name", "contains", "X_100%"}, 1},
		{Filter{"the name", "contains", "100_"}, 0}, {Filter{"id", "eq", "9007199254740993"}, 1}, {Filter{"id", "gt", "5"}, 2}, {Filter{"id", "lt", "5"}, 1},
		{Filter{"born", "null", ""}, 2}, {Filter{"born", "notnull", ""}, 1}, {Filter{"id", "contains", "7199"}, 2},
	} {
		if p := page(PageRequest{Filter: &f.f}); len(p.Rows) != f.want || *p.Total != int64(f.want) {
			t.Errorf("%+v: %d rows, total %d; want %d", f.f, len(p.Rows), *p.Total, f.want)
		}
	}
	if p := page(PageRequest{Sort: "id", Desc: true}); *p.Rows[0][0] != "9007199254740993" {
		t.Errorf("sorted: %s", *p.Rows[0][0])
	}
	for _, r := range []PageRequest{{Table: pets, Sort: "nope"}, {Table: pets, Filter: &Filter{"id", "; DROP", "1"}}, {Table: pets, After: "-1"}} {
		if _, err := Rows(ctx, run, engine, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", r, err)
		}
	}
	if _, err := Rows(ctx, run, engine, PageRequest{Table: "gone"}); !errors.As(err, &dbErr) {
		t.Errorf("no such table: %v", err)
	}

	// One row changes, not its neighbour.
	key := map[string]string{"id": "9007199254740993"}
	change := func(c Change) error {
		c.Table = pets
		return ChangeRow(ctx, run, engine, c)
	}
	if err := change(Change{Action: "update", Key: key, Values: map[string]*string{"the name": ptr("O'Rex"), "born": nil}}); err != nil {
		t.Fatalf("update: %v", err)
	}
	// Setting what is there already is no error.
	if err := change(Change{Action: "update", Key: key, Values: map[string]*string{"the name": ptr("O'Rex")}}); err != nil {
		t.Fatalf("the same update: %v", err)
	}
	if p := page(PageRequest{}); *p.Rows[2][1] != "O'Rex" || *p.Rows[1][1] != "neighbour" {
		t.Errorf("after the update: %q %q", *p.Rows[1][1], *p.Rows[2][1])
	}
	if err := change(Change{Action: "delete", Key: key}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := change(Change{Action: "delete", Key: key}); !errors.Is(err, errGone) {
		t.Errorf("delete it again: %v", err)
	}
	for _, c := range []Change{
		{Action: "delete", Key: map[string]string{"the name": "x"}}, {Action: "delete", Key: map[string]string{"id": "1", "born": "2020-02-29"}},
		{Action: "delete"}, {Action: "update", Key: key}, {Action: "drop", Key: key}, {Action: "update", Key: key, Values: map[string]*string{"nope": nil}},
	} {
		if err := change(c); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if p := page(PageRequest{}); len(p.Rows) != 2 {
		t.Errorf("%d rows left", len(p.Rows))
	}

	// A table without a key shows, and is not edited.
	var values []string
	for i := range PageRows + 5 {
		values = append(values, fmt.Sprintf("(%d, 'row %d')", i, i))
	}
	res := must("INSERT INTO loose VALUES "+strings.Join(values, ", ")+"; SELECT a, b FROM loose WHERE a < 2 ORDER BY a; SELECT a FROM loose WHERE a < 0", true)
	if *res[0].Affected != PageRows+5 || len(res[1].Rows) != 2 || *res[1].Rows[1][1] != "row 1" || res[1].Affected != nil || res[2].Affected != nil || len(res[2].Rows) != 0 {
		t.Errorf("results %+v", res)
	}
	p = page(PageRequest{Table: "loose", Sort: "a"})
	if p.Editable || len(p.Rows) != PageRows || p.Next != fmt.Sprint(PageRows) || *p.Total != PageRows+5 {
		t.Errorf("loose: %d rows, next %q, total %d", len(p.Rows), p.Next, *p.Total)
	}
	if p = page(PageRequest{Table: "loose", Sort: "a", After: p.Next}); len(p.Rows) != 5 || p.Next != "" || *p.Rows[4][0] != fmt.Sprint(PageRows+4) {
		t.Errorf("the next page: %d rows", len(p.Rows))
	}
	if err := ChangeRow(ctx, run, engine, Change{Table: "loose", Action: "delete", Key: map[string]string{"a": "1"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a row without a key: %v", err)
	}

	// Many rows are cut, and a mistake says what is wrong.
	many := "SELECT x.a FROM loose x, loose y"
	if r := must(many, false)[0]; len(r.Rows) != MaxResultRows || !r.Truncated {
		t.Errorf("%d rows, truncated %v", len(r.Rows), r.Truncated)
	}
	if _, err := Query(ctx, run, engine, "SELECT 1; SELEKT 2", false); !errors.As(err, &dbErr) || !strings.Contains(err.Error(), "SELEKT") {
		t.Errorf("a mistake: %v", err)
	}
}

// A statement the database does not stop by itself is stopped.
func TestMySQLStops(t *testing.T) {
	was := stopAfter
	stopAfter = 20 * time.Millisecond
	defer func() { stopAfter = was }()
	var lock string
	locked, killed := make(chan struct{}), make(chan struct{})
	run := func(ctx context.Context, cmd []string, input string) (string, error) {
		if m := regexp.MustCompile(`GET_LOCK\('(\w+)'`).FindStringSubmatch(input); m != nil {
			lock = m[1]
			close(locked)
			select {
			case <-killed:
				return answer(cmd, "", 1, "ERROR 2013 (HY000) at line 6: Lost connection to MySQL server during query"), nil
			case <-time.After(10 * time.Second):
				return "", errors.New("not stopped")
			}
		}
		<-locked
		switch input {
		case "SELECT IS_USED_LOCK('" + lock + "') AS holder;\n":
			return answer(cmd, "<resultset><row>\n\t<field name=\"holder\">42</field>\n</row></resultset>\n", 0, ""), nil
		case "KILL 42;\n":
			close(killed)
			return answer(cmd, "", 0, ""), nil
		}
		t.Errorf("sent %q", input)
		return "", errors.New("unexpected")
	}
	if _, err := Query(context.Background(), run, "mysql", "update pets set born = now()", true); err == nil || !strings.Contains(err.Error(), "longer than 15 seconds") {
		t.Errorf("a statement that was stopped: %v", err)
	}
}
