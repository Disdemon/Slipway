package dbdata

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

type postgres struct{}

var pg = dialect{
	ident: func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` },
	text:  func(_ Column, expr string) string { return expr + "::text" },
	// PostgreSQL gives a quoted value the type of the column beside it.
	value: func(_ Column, v string) (string, error) { return pgQuote(v) },
	like: func(expr, v string) string {
		v = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(v)
		q, err := pgQuote("%" + v + "%")
		if err != nil {
			return "false"
		}
		return expr + " ILIKE " + q
	},
}

func pgQuote(v string) (string, error) {
	if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
		return "", invalidf("a value has a zero byte or text that is not UTF-8")
	}
	return "'" + strings.ReplaceAll(v, "'", "''") + "'", nil
}

// psql keeps few rows in memory at a time, so a query that returns a whole
// table does not fill the container's memory. $2 stands for NULL, $3 are the
// session's settings, and $4 is the database, or empty for the app's.
const psql = `export PGPASSWORD="$POSTGRES_PASSWORD" PGCLIENTENCODING=UTF8 PGOPTIONS="$3"; ` +
	`exec psql -X -q --csv -P null="$2" -v ON_ERROR_STOP=1 -v FETCH_COUNT=200 -U "$POSTGRES_USER" -d "${4:-$POSTGRES_DB}"`

// run runs statements and returns what each printed.
func (p postgres) run(ctx context.Context, run Run, statements []string, write bool) ([]Result, error) {
	return p.runIn(ctx, run, "", statements, write)
}

// runIn is run in the database named db; empty is the app's.
func (postgres) runIn(ctx context.Context, run Run, db string, statements []string, write bool) ([]Result, error) {
	mark, null := newMark(), newMark()
	opts := fmt.Sprintf("-c statement_timeout=%d -c lock_timeout=5000 -c standard_conforming_strings=on", Timeout.Milliseconds())
	if !write {
		opts += " -c default_transaction_read_only=on"
	}
	var in strings.Builder
	for _, s := range statements {
		// The mark ends a statement's output, with the rows it affected.
		fmt.Fprintf(&in, "%s\n;\n\\echo %s :ROW_COUNT\n", s, mark)
	}
	out, err := exec(ctx, run, psql, in.String(), null, opts, db)
	if err != nil {
		var e *Error
		if errors.As(err, &e) {
			e.Message = strings.TrimPrefix(e.Message, "ERROR:  ")
		}
		return nil, err
	}
	var results []Result
	text := out.text + "\n"
	for _, s := range statements {
		part, rest, ended := cutLine(text, mark+" ")
		r := Result{Statement: s}
		if strings.TrimSpace(part) == "" && ended {
			n, _, _ := strings.Cut(rest, "\n")
			r.Affected = parseInt(&n)
		} else if err := readCSV(part, null, &r); err != nil {
			return nil, err
		}
		if !ended {
			r.Truncated = true
			return append(results, r), nil
		}
		results = append(results, r)
		_, text, _ = strings.Cut(rest, "\n")
	}
	return results, nil
}

// cutLine cuts s at the first line that starts with prefix.
func cutLine(s, prefix string) (before, after string, found bool) {
	if strings.HasPrefix(s, prefix) {
		return "", s[len(prefix):], true
	}
	i := strings.Index(s, "\n"+prefix)
	if i < 0 {
		return s, "", false
	}
	return s[:i+1], s[i+1+len(prefix):], true
}

func readCSV(text, null string, r *Result) error {
	cr := csv.NewReader(strings.NewReader(strings.ToValidUTF8(text, "\uFFFD")))
	cr.FieldsPerRecord = -1
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			// The last row of an output that was cut is half a row.
			if r.Columns != nil {
				r.Truncated = true
				return nil
			}
			return fmt.Errorf("read the database's answer: %w", err)
		}
		if r.Columns == nil {
			r.Columns = rec
			continue
		}
		if len(rec) != len(r.Columns) {
			r.Truncated = true
			return nil
		}
		if len(r.Rows) == MaxResultRows {
			r.Truncated = true
			return nil
		}
		row := make([]*string, len(rec))
		for i := range rec {
			if rec[i] != null {
				row[i] = &rec[i]
			}
		}
		r.Rows = append(r.Rows, row)
	}
}

func (p postgres) tables(ctx context.Context, run Run) ([]Table, error) {
	res, err := p.run(ctx, run, []string{`SELECT n.nspname, c.relname, CASE WHEN c.relkind IN ('v', 'm') THEN 'view' ELSE 'table' END,
  CASE WHEN c.relkind IN ('r', 'm') THEN c.reltuples::bigint ELSE -1 END,
  CASE WHEN c.relkind IN ('r', 'm') THEN pg_total_relation_size(c.oid) ELSE -1 END
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f') AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
ORDER BY n.nspname <> 'public', n.nspname, c.relname LIMIT 500`}, false)
	if err != nil {
		return nil, err
	}
	return tablesOf(res[0].Rows), nil
}

// tablesOf reads rows of schema, name, kind, rows and bytes.
func tablesOf(rows [][]*string) []Table {
	out := []Table{}
	for _, r := range rows {
		if len(r) == 5 {
			out = append(out, Table{Schema: deref(r[0]), Name: deref(r[1]), Kind: deref(r[2]), Rows: parseInt(r[3]), Bytes: parseInt(r[4])})
		}
	}
	return out
}

func (p postgres) columns(ctx context.Context, run Run, schema, table string) ([]Column, error) {
	name, err := pgQuote(pg.table(schema, table))
	if err != nil {
		return nil, err
	}
	res, err := p.run(ctx, run, []string{`SELECT a.attname, pg_catalog.format_type(a.atttypid, a.atttypmod), NOT a.attnotnull, coalesce(i.indisprimary, false),
  a.atthasdef OR a.attidentity <> '', a.attgenerated <> '' OR a.attidentity = 'a' OR a.atttypid = 'bytea'::regtype
FROM pg_catalog.pg_attribute a
LEFT JOIN pg_catalog.pg_index i ON i.indrelid = a.attrelid AND i.indisprimary AND a.attnum = ANY (i.indkey)
WHERE a.attrelid = ` + name + `::regclass AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum`}, false)
	if err != nil {
		return nil, err
	}
	var cols []Column
	for _, r := range res[0].Rows {
		is := func(i int) bool { return deref(r[i]) == "t" }
		cols = append(cols, Column{Name: deref(r[0]), Type: deref(r[1]), Nullable: is(2), Key: is(3), Default: is(4), ReadOnly: is(5)})
	}
	return cols, nil
}

func (p postgres) page(ctx context.Context, run Run, r PageRequest) (Page, error) {
	cols, err := p.columns(ctx, run, r.Schema, r.Table)
	if err != nil {
		return Page{}, err
	}
	rows, count, offset, err := pg.selects(cols, r)
	if err != nil {
		return Page{}, err
	}
	res, err := p.run(ctx, run, []string{count, rows}, false)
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

func (p postgres) query(ctx context.Context, run Run, sql string, write bool) ([]Result, error) {
	statements, err := split(sql, false)
	if err != nil {
		return nil, err
	}
	return p.run(ctx, run, statements, write)
}

func (p postgres) change(ctx context.Context, run Run, c Change) error {
	cols, err := p.columns(ctx, run, c.Schema, c.Table)
	if err != nil {
		return err
	}
	stmt, _, err := pg.statement(cols, c)
	if err != nil {
		return err
	}
	res, err := p.run(ctx, run, []string{stmt}, true)
	if err != nil {
		return err
	}
	if n := res[0].Affected; n != nil && *n == 0 {
		return errGone
	}
	return nil
}
