package dbdata

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// mysql is MySQL and MariaDB.
type mysql struct {
	client string
	// vars is what the names of the container's variables start with.
	vars string
}

var (
	numericType = regexp.MustCompile(`^(tinyint|smallint|mediumint|int|bigint|decimal|float|double|year)\b`)
	binaryType  = regexp.MustCompile(`^(binary|varbinary|tinyblob|blob|mediumblob|longblob|bit|geometry|point|linestring|polygon|multi\w+|geom\w+|vector)\b`)
	numberRe    = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$`)
	// clientWordRe is a command to the client rather than the database.
	clientWordRe = regexp.MustCompile(`(?i)^(source|system|tee|notee|pager|nopager|edit|delimiter|connect)\b`)
)

var my = dialect{
	ident: func(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" },
	text: func(c Column, expr string) string {
		if binaryType.MatchString(c.Type) {
			return "HEX(" + expr + ")"
		}
		return "CAST(" + expr + " AS CHAR)"
	},
	value: func(c Column, v string) (string, error) {
		// Numbers stay numbers: text compares with a BIGINT as a double,
		// which takes neighbours for each other.
		if numericType.MatchString(c.Type) {
			if !numberRe.MatchString(v) {
				return "", invalidf("%s takes a number, not %q", c.Name, v)
			}
			return v, nil
		}
		return myQuote(v)
	},
	like: func(expr, v string) string {
		q, err := myQuote("%" + strings.NewReplacer(`!`, `!!`, `%`, `!%`, `_`, `!_`).Replace(v) + "%")
		if err != nil {
			return "FALSE"
		}
		return expr + " LIKE " + q + " ESCAPE '!'"
	},
}

// myQuote writes text in hex, which needs no escaping whatever the server's
// SQL mode says of backslashes and quotes.
func myQuote(v string) (string, error) {
	if !utf8.ValidString(v) {
		return "", invalidf("a value has text that is not UTF-8")
	}
	return "CONVERT(X'" + hex.EncodeToString([]byte(v)) + "' USING utf8mb4)", nil
}

// script starts the client as root of the service's database. The password
// goes in a file only the container's root reads, not on a command line.
func (m mysql) script() string {
	return `printf '[client]\nuser=root\npassword="%s"\n' "$` + m.vars + `_ROOT_PASSWORD" >"$d/cnf"; exec ` +
		m.client + ` --defaults-extra-file="$d/cnf" --skip-reconnect --xml --quick --default-character-set=utf8mb4 "$` + m.vars + `_DATABASE"`
}

var atLineRe = regexp.MustCompile(`^(ERROR \d+ \(\w+\)) at line \d+: `)

func (m mysql) run(ctx context.Context, run Run, statements []string, write bool) ([]Result, error) {
	mark := newMark()
	var in strings.Builder
	limit := fmt.Sprintf("SET SESSION max_execution_time = %d", Timeout.Milliseconds())
	if m.client == "mariadb" {
		limit = fmt.Sprintf("SET SESSION max_statement_time = %d", int(Timeout.Seconds()))
	}
	fmt.Fprintf(&in, "%s;\nSET SESSION lock_wait_timeout = 5;\nSET SESSION innodb_lock_wait_timeout = 5;\nDO GET_LOCK('%s', 0);\n", limit, mark)
	if !write {
		in.WriteString("SET SESSION TRANSACTION READ ONLY;\n")
	}
	for _, s := range statements {
		// The marked result ends a statement's, with the rows it affected.
		fmt.Fprintf(&in, "%s\n;\nSELECT ROW_COUNT() AS `%s`;\n", s, mark)
	}
	stopped := m.watch(ctx, run, mark)
	out, err := exec(ctx, run, m.script(), in.String())
	if stopped() && err != nil {
		return nil, &Error{fmt.Sprintf("this ran for longer than %d seconds, so it was stopped", int(Timeout.Seconds()))}
	}
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			e.Message = atLineRe.ReplaceAllString(e.Message, "$1: ")
		}
		return nil, err
	}
	return readXML(out, mark, statements)
}

// stopAfter is when a request that is still running is ended from outside.
var stopAfter = Timeout + 3*time.Second

// watch ends the connection that holds the lock named mark if it is still
// there after stopAfter. The database's own limit is for SELECT only in MySQL,
// where it also, rarely, does not come. The function it returns ends the watch
// and says whether the connection was ended.
func (m mysql) watch(ctx context.Context, run Run, mark string) func() bool {
	over, done := make(chan struct{}), make(chan bool, 1)
	go func() {
		t := time.NewTimer(stopAfter)
		defer t.Stop()
		select {
		case <-over:
			done <- false
		case <-t.C:
			// Whoever asked may have left: the database must stop all the same.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			done <- m.stop(ctx, run, mark)
		}
	}()
	return func() bool {
		if ctx.Err() != nil {
			return false // Nobody waits for the answer: the watch goes on.
		}
		close(over)
		return <-done
	}
}

var lockHolderRe = regexp.MustCompile(`<field name="holder">(\d+)</field>`)

func (m mysql) stop(ctx context.Context, run Run, mark string) bool {
	out, err := exec(ctx, run, m.script(), "SELECT IS_USED_LOCK('"+mark+"') AS holder;\n")
	id := lockHolderRe.FindStringSubmatch(out.text)
	if err != nil || id == nil {
		return false
	}
	_, err = exec(ctx, run, m.script(), "KILL "+id[1]+";\n")
	return err == nil
}

type xmlField struct {
	Name string `xml:"name,attr"`
	Nil  bool   `xml:"nil,attr"`
	Text string `xml:",chardata"`
}

// readXML reads the client's results, one document each. Those up to a
// marked one are of one statement; of several, as CALL returns, the last is
// kept.
func readXML(out output, mark string, statements []string) ([]Result, error) {
	dec := xml.NewDecoder(strings.NewReader(cleanXML(out.text)))
	var results []Result
	var cur Result
	// sets is how many results the statement has returned.
	sets := 0
	end := func(err error) ([]Result, error) {
		if !out.cut {
			return results, err
		}
		if len(results) < len(statements) {
			cur.Statement, cur.Truncated = statements[len(results)], true
			results = append(results, cur)
		}
		return results, nil
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return end(nil)
		}
		if err != nil {
			return end(fmt.Errorf("read the database's answer: %w", err))
		}
		el, ok := tok.(xml.StartElement)
		if !ok || el.Name.Local != "resultset" {
			continue
		}
		set, marked, err := readSet(dec, mark)
		switch {
		case marked != nil:
			if sets == 0 {
				cur.Affected = parseInt(marked)
			}
			if len(results) == len(statements) {
				return nil, errors.New("the database answered more than it was asked")
			}
			cur.Statement = statements[len(results)]
			results = append(results, cur)
			cur, sets = Result{}, 0
		default:
			cur = set
			sets++
		}
		if err != nil {
			return end(fmt.Errorf("read the database's answer: %w", err))
		}
	}
}

// readSet reads one result up to its end. marked is its value when it is
// the one that ends a statement.
func readSet(dec *xml.Decoder, mark string) (set Result, marked *string, err error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return set, nil, err
		}
		switch el := tok.(type) {
		case xml.EndElement:
			if el.Name.Local == "resultset" {
				return set, marked, nil
			}
		case xml.StartElement:
			var row struct {
				Fields []xmlField `xml:"field"`
			}
			if err := dec.DecodeElement(&row, &el); err != nil {
				return set, nil, err
			}
			if len(row.Fields) == 1 && row.Fields[0].Name == mark {
				marked = &row.Fields[0].Text
				continue
			}
			if set.Columns == nil {
				for _, f := range row.Fields {
					set.Columns = append(set.Columns, f.Name)
				}
			}
			if len(set.Rows) == MaxResultRows {
				set.Truncated = true
				continue
			}
			cells := make([]*string, len(row.Fields))
			for i := range row.Fields {
				if !row.Fields[i].Nil {
					cells[i] = &row.Fields[i].Text
				}
			}
			set.Rows = append(set.Rows, cells)
		}
	}
}

// cleanXML replaces what XML cannot hold: the client writes a column's bytes
// as they are.
func cleanXML(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
			return utf8.RuneError
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

func (m mysql) tables(ctx context.Context, run Run) ([]Table, error) {
	res, err := m.run(ctx, run, []string{`SELECT table_schema, table_name, IF(table_type LIKE '%VIEW', 'view', 'table'),
  IF(table_type LIKE '%VIEW', NULL, table_rows), IF(table_type LIKE '%VIEW', NULL, data_length + index_length)
FROM information_schema.tables
WHERE table_schema NOT IN ('information_schema', 'performance_schema', 'mysql', 'sys')
ORDER BY table_schema <> DATABASE(), table_schema, table_name LIMIT 500`}, false)
	if err != nil {
		return nil, err
	}
	return tablesOf(res[0].Rows), nil
}

func (m mysql) columns(ctx context.Context, run Run, schema, table string) ([]Column, error) {
	db := "DATABASE()"
	if schema != "" {
		var err error
		if db, err = myQuote(schema); err != nil {
			return nil, err
		}
	}
	name, err := myQuote(table)
	if err != nil {
		return nil, err
	}
	res, err := m.run(ctx, run, []string{`SELECT column_name, column_type, is_nullable, column_key, column_default IS NOT NULL OR extra LIKE '%auto_increment%',
  extra LIKE '%GENERATED' OR extra LIKE '%PERSISTENT%'
FROM information_schema.columns WHERE table_schema = ` + db + ` AND table_name = ` + name + ` ORDER BY ordinal_position`}, false)
	if err != nil {
		return nil, err
	}
	var cols []Column
	for _, r := range res[0].Rows {
		typ := deref(r[1])
		cols = append(cols, Column{Name: deref(r[0]), Type: typ, Nullable: deref(r[2]) == "YES", Key: deref(r[3]) == "PRI",
			Default: deref(r[4]) == "1", ReadOnly: deref(r[5]) == "1" || binaryType.MatchString(typ)})
	}
	if len(cols) == 0 {
		return nil, &Error{"there is no table " + table}
	}
	return cols, nil
}

func (m mysql) page(ctx context.Context, run Run, r PageRequest) (Page, error) {
	cols, err := m.columns(ctx, run, r.Schema, r.Table)
	if err != nil {
		return Page{}, err
	}
	rows, count, offset, err := my.selects(cols, r)
	if err != nil {
		return Page{}, err
	}
	res, err := m.run(ctx, run, []string{count, rows}, false)
	if err != nil {
		return Page{}, err
	}
	if len(res) < 2 {
		return Page{}, errors.New("the database's answer was cut short")
	}
	total, err := number(res[0].Rows)
	if err != nil {
		return Page{}, err
	}
	return finish(cols, res[1].Rows, total, offset), nil
}

func (m mysql) query(ctx context.Context, run Run, sql string, write bool) ([]Result, error) {
	statements, err := split(sql, true)
	if err != nil {
		return nil, err
	}
	for _, s := range statements {
		if w := clientWordRe.FindString(s); w != "" {
			return nil, invalidf("%s is a command for the database's console, not for a query", w)
		}
	}
	return m.run(ctx, run, statements, write)
}

func (m mysql) change(ctx context.Context, run Run, c Change) error {
	cols, err := m.columns(ctx, run, c.Schema, c.Table)
	if err != nil {
		return err
	}
	stmt, count, err := my.statement(cols, c)
	if err != nil {
		return err
	}
	statements := []string{stmt}
	if count != "" {
		// An update to what a row already holds affects none, so the row
		// is counted first.
		statements = []string{count, stmt}
	}
	res, err := m.run(ctx, run, statements, true)
	if err != nil {
		return err
	}
	if count != "" {
		if n, err := number(res[0].Rows); err == nil && n == 0 {
			return errGone
		}
	}
	return nil
}
