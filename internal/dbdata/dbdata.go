// Package dbdata reads and changes what is in a database DokForge runs, for
// the dashboard's Data tab. It runs the database's own client inside its
// container and reads the client's output, so dokd needs no way in of its
// own. See docs/adr/0061-database-data.md.
package dbdata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// Timeout is how long the database may work on one request.
	Timeout = 15 * time.Second
	// PageRows is how many rows a page has.
	PageRows = 50
	// MaxResultRows is the most rows a query's result shows.
	MaxResultRows = 500
	// maxCell is the most characters of a cell that are read. Longer ones
	// are cut, and cannot be edited.
	maxCell = 4000
	// maxOutput is the most a client may print; reading stops there.
	maxOutput = 4 << 20
	// maxCount is as far as a table's rows are counted.
	maxCount = 100_000
)

// Run runs a command in the database's container with input, and returns
// what it printed.
type Run func(ctx context.Context, command []string, input string) (string, error)

// Error is a message from the database, such as a syntax error.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// ErrInvalid is a request that makes no sense, whatever the database holds.
var ErrInvalid = errors.New("invalid")

type invalid struct{ msg string }

func (e *invalid) Error() string        { return e.msg }
func (e *invalid) Is(target error) bool { return target == ErrInvalid }

func invalidf(format string, args ...any) error { return &invalid{fmt.Sprintf(format, args...)} }

// Table is a table, a view, a collection of documents, or Redis's keys.
type Table struct {
	// Schema is the schema, or MongoDB's or Redis's database.
	Schema string `json:"schema,omitempty"`
	Name   string `json:"name"`
	// Kind is table, view, collection or keys.
	Kind string `json:"kind"`
	// Rows is the database's own estimate, nil when it has none.
	Rows *int64 `json:"rows,omitempty"`
	// Bytes it takes on disk, nil when not known.
	Bytes *int64 `json:"bytes,omitempty"`
}

// Column is a column of a table.
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Nullable bool   `json:"nullable,omitempty"`
	// Key is set on the columns of the primary key.
	Key bool `json:"key,omitempty"`
	// Default is set when the database fills the column in by itself.
	Default bool `json:"default,omitempty"`
	// ReadOnly columns are computed, or hold bytes that are not text.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Filter keeps the rows whose Column compares to Value as Op says: eq, ne,
// gt, lt, contains, null or notnull. For MongoDB, Value is a query as JSON
// and the rest is empty; for Redis, a pattern of keys.
type Filter struct {
	Column string
	Op     string
	Value  string
}

// PageRequest asks for a page of a table's rows.
type PageRequest struct {
	Schema, Table string
	Filter        *Filter
	// Sort is a column to sort by, else rows come in the order of the
	// primary key.
	Sort string
	Desc bool
	// After is the Next of the page before.
	After string
}

// Page is some rows of a table. A nil cell is NULL.
type Page struct {
	Columns []Column    `json:"columns"`
	Rows    [][]*string `json:"rows"`
	// Cut lists the cells, as [row, column], whose text is longer than
	// what is here.
	Cut [][2]int `json:"cut,omitempty"`
	// Next asks for the page after this one; empty on the last.
	Next string `json:"next,omitempty"`
	// Total rows that match, counted up to a limit: More is set beyond it.
	Total *int64 `json:"total,omitempty"`
	More  bool   `json:"more,omitempty"`
	// Editable tables have a primary key to tell their rows apart.
	Editable bool `json:"editable"`
}

// Result is what one statement of a query did.
type Result struct {
	Statement string      `json:"statement"`
	Columns   []string    `json:"columns,omitempty"`
	Rows      [][]*string `json:"rows,omitempty"`
	// Affected rows of a statement that returns none.
	Affected *int64 `json:"affected,omitempty"`
	// Truncated is set when there was more than Rows holds.
	Truncated bool `json:"truncated,omitempty"`
}

// Change is one row to insert, update or delete.
type Change struct {
	Schema string `json:"schema,omitempty"`
	Table  string `json:"table"`
	// Action is insert, update or delete.
	Action string `json:"action"`
	// Key is the row's primary key, for update and delete.
	Key map[string]string `json:"key,omitempty"`
	// Values are the columns to set; null is NULL. A new row's other
	// columns get their defaults.
	Values map[string]*string `json:"values,omitempty"`
}

// engine is what the Data tab can do with a kind of database.
type engine interface {
	tables(ctx context.Context, run Run) ([]Table, error)
	page(ctx context.Context, run Run, r PageRequest) (Page, error)
}

// sqlEngine is an engine that also takes SQL and changes to rows.
type sqlEngine interface {
	engine
	query(ctx context.Context, run Run, sql string, write bool) ([]Result, error)
	change(ctx context.Context, run Run, c Change) error
}

var engines = map[string]engine{
	"postgres": postgres{},
	"mysql":    mysql{client: "mysql", vars: "MYSQL"},
	"mariadb":  mysql{client: "mariadb", vars: "MARIADB"},
	"mongodb":  mongo{},
	"redis":    redis{},
}

func engineOf(name string) (engine, error) {
	e, ok := engines[name]
	if !ok {
		return nil, invalidf("the Data tab does not know %s databases", name)
	}
	return e, nil
}

func sqlEngineOf(name string) (sqlEngine, error) {
	e, err := engineOf(name)
	if err != nil {
		return nil, err
	}
	s, ok := e.(sqlEngine)
	if !ok {
		return nil, invalidf("the Data tab only shows what is in a %s database: use its console to change it", name)
	}
	return s, nil
}

// Tables lists what is in a database.
func Tables(ctx context.Context, run Run, engine string) ([]Table, error) {
	e, err := engineOf(engine)
	if err != nil {
		return nil, err
	}
	return e.tables(ctx, run)
}

// Rows returns a page of a table.
func Rows(ctx context.Context, run Run, engine string, r PageRequest) (Page, error) {
	e, err := engineOf(engine)
	if err != nil {
		return Page{}, err
	}
	if r.Table == "" {
		return Page{}, invalidf("say which table")
	}
	return e.page(ctx, run, r)
}

// Query runs SQL, one statement after the other, and stops at the first
// that fails. Without write, the database refuses to change anything.
func Query(ctx context.Context, run Run, engine, sql string, write bool) ([]Result, error) {
	e, err := sqlEngineOf(engine)
	if err != nil {
		return nil, err
	}
	return e.query(ctx, run, sql, write)
}

// ChangeRow inserts, updates or deletes one row.
func ChangeRow(ctx context.Context, run Run, engine string, c Change) error {
	e, err := sqlEngineOf(engine)
	if err != nil {
		return err
	}
	switch {
	case c.Table == "":
		return invalidf("say which table")
	case c.Action != "insert" && c.Action != "update" && c.Action != "delete":
		return invalidf("a change is an insert, an update or a delete, not %q", c.Action)
	case c.Action != "insert" && len(c.Key) == 0:
		return invalidf("say which row, by its primary key")
	case c.Action == "update" && len(c.Values) == 0:
		return invalidf("nothing to change")
	}
	return e.change(ctx, run, c)
}

// ---- Running a client ----

// newMark is text no output holds by chance.
func newMark() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "dokforge" + hex.EncodeToString(b[:])
}

// wrapper runs the client given as $0, with its errors apart, and stops it
// once it has printed enough. The mark $1 and the exit code follow the
// output, then the errors. The output is cut by closing the pipe and ending
// the client, so it stops reading a table no one will see: MySQL's takes no
// notice of a closed pipe. The client is what the subshell becomes with exec.
const wrapper = `umask 077; d=$(mktemp -d) || exit 1; trap 'rm -rf "$d"' EXIT
{ ( sh -c 'echo "$PPID"' >"$d/pid"; %s ) 2>"$d/err"; echo $? >"$d/code"; } 2>/dev/null | { head -c %d; [ -e "$d/code" ] || kill "$(cat "$d/pid")" 2>/dev/null; }
printf '\n%%s %%s\n' "$1" "$(cat "$d/code" 2>/dev/null || echo cut)"; head -c 8192 "$d/err"`

// output is what a client printed.
type output struct {
	text string
	// cut is set when it printed more than text holds.
	cut bool
}

// exec runs script, a shell command that starts a client, with args as its
// $2 and on. Its failure is an *Error.
func exec(ctx context.Context, run Run, script, input string, args ...string) (output, error) {
	mark := newMark()
	cmd := append([]string{"/bin/sh", "-c", fmt.Sprintf(wrapper, script, maxOutput), "dokforge", mark}, args...)
	all, err := run(ctx, cmd, input)
	if err != nil {
		return output{}, err
	}
	i := strings.LastIndex(all, "\n"+mark+" ")
	if i < 0 {
		return output{}, &Error{"the database's client did not finish: " + firstLines(all)}
	}
	code, stderr, _ := strings.Cut(all[i+len(mark)+2:], "\n")
	out := output{text: all[:i], cut: i >= maxOutput}
	if code != "0" && !out.cut {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(out.text)
		}
		if msg == "" {
			msg = "the database's client failed with exit code " + code
		}
		return out, &Error{firstLines(msg)}
	}
	return out, nil
}

// firstLines cuts a message to what a person reads.
func firstLines(s string) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, "?"))
	if lines := strings.Split(s, "\n"); len(lines) > 12 {
		s = strings.Join(lines[:12], "\n") + "\n…"
	}
	return s
}

// ---- What the SQL databases share ----

// dialect is how a SQL database writes things.
type dialect struct {
	ident func(string) string
	// text casts a column to text.
	text func(c Column, expr string) string
	// value writes a value to store in or compare with c.
	value func(c Column, v string) (string, error)
	// like compares text with a pattern that contains v.
	like func(expr, v string) string
}

func (d dialect) table(schema, name string) string {
	if schema == "" {
		return d.ident(name)
	}
	return d.ident(schema) + "." + d.ident(name)
}

func column(cols []Column, name string) (Column, error) {
	i := slices.IndexFunc(cols, func(c Column) bool { return c.Name == name })
	if i < 0 {
		return Column{}, invalidf("the table has no column %s", name)
	}
	return cols[i], nil
}

func hasKey(cols []Column) bool {
	return slices.ContainsFunc(cols, func(c Column) bool { return c.Key })
}

// where writes a filter.
func (d dialect) where(cols []Column, f *Filter) (string, error) {
	if f == nil || f.Column == "" {
		return "", nil
	}
	c, err := column(cols, f.Column)
	if err != nil {
		return "", err
	}
	col := "t." + d.ident(c.Name)
	switch f.Op {
	case "null":
		return " WHERE " + col + " IS NULL", nil
	case "notnull":
		return " WHERE " + col + " IS NOT NULL", nil
	case "contains":
		return " WHERE " + d.like(d.text(c, col), f.Value), nil
	}
	op, ok := map[string]string{"eq": "=", "ne": "<>", "gt": ">", "lt": "<"}[f.Op]
	if !ok {
		return "", invalidf("no such comparison: %q", f.Op)
	}
	v, err := d.value(c, f.Value)
	if err != nil {
		return "", err
	}
	return " WHERE " + col + " " + op + " " + v, nil
}

// selects writes the two statements of a page: its rows, one more than a
// page to tell whether there is a next, and the count of all that match.
func (d dialect) selects(cols []Column, r PageRequest) (rows, count string, offset int, err error) {
	if r.After != "" {
		if offset, err = strconv.Atoi(r.After); err != nil || offset < 0 {
			return "", "", 0, invalidf("no such page: %q", r.After)
		}
	}
	where, err := d.where(cols, r.Filter)
	if err != nil {
		return "", "", 0, err
	}
	var list, order []string
	for _, c := range cols {
		// One character more than is shown tells that it was cut.
		list = append(list, fmt.Sprintf("LEFT(%s, %d) AS %s", d.text(c, "t."+d.ident(c.Name)), maxCell+1, d.ident(c.Name)))
		if c.Key {
			order = append(order, "t."+d.ident(c.Name))
		}
	}
	if len(list) == 0 {
		return "", "", 0, invalidf("the table has no columns")
	}
	if r.Sort != "" {
		c, err := column(cols, r.Sort)
		if err != nil {
			return "", "", 0, err
		}
		by := "t." + d.ident(c.Name)
		dir := ""
		if r.Desc {
			dir = " DESC"
		}
		order = append([]string{by + dir}, slices.DeleteFunc(order, func(o string) bool { return o == by })...)
	}
	from := " FROM " + d.table(r.Schema, r.Table) + " t" + where
	rows = "SELECT " + strings.Join(list, ", ") + from
	if len(order) > 0 {
		rows += " ORDER BY " + strings.Join(order, ", ")
	}
	rows += fmt.Sprintf(" LIMIT %d OFFSET %d", PageRows+1, offset)
	count = fmt.Sprintf("SELECT COUNT(*) FROM (SELECT 1 AS one%s LIMIT %d) c", from, maxCount+1)
	return rows, count, offset, nil
}

// finish makes a page of the rows read for it.
func finish(cols []Column, rows [][]*string, total int64, offset int) Page {
	p := Page{Columns: cols, Rows: rows, Editable: hasKey(cols)}
	if len(rows) > PageRows {
		p.Rows = rows[:PageRows]
		p.Next = strconv.Itoa(offset + PageRows)
	}
	if p.Rows == nil {
		p.Rows = [][]*string{}
	}
	p.Cut = cut(p.Rows)
	if total > maxCount {
		total, p.More = maxCount, true
	}
	p.Total = &total
	return p
}

// cut shortens cells that are too long, and says which.
func cut(rows [][]*string) [][2]int {
	var out [][2]int
	for i, row := range rows {
		for j, v := range row {
			if v == nil || len(*v) <= maxCell {
				continue
			}
			if r := []rune(*v); len(r) > maxCell {
				s := string(r[:maxCell])
				rows[i][j] = &s
				out = append(out, [2]int{i, j})
			}
		}
	}
	return out
}

// statement writes a change, and one that counts the rows it is about.
func (d dialect) statement(cols []Column, c Change) (change, count string, err error) {
	table := d.table(c.Schema, c.Table)
	literal := func(name string, v *string) (string, string, error) {
		col, err := column(cols, name)
		if err != nil {
			return "", "", err
		}
		if col.ReadOnly {
			return "", "", invalidf("%s cannot be changed here", name)
		}
		if v == nil {
			return d.ident(name), "NULL", nil
		}
		lit, err := d.value(col, *v)
		return d.ident(name), lit, err
	}
	var where []string
	if c.Action != "insert" {
		for _, col := range cols {
			v, ok := c.Key[col.Name]
			switch {
			case col.Key && !ok:
				return "", "", invalidf("the row's key needs %s too", col.Name)
			case !col.Key && ok:
				return "", "", invalidf("%s is not in the table's primary key", col.Name)
			case ok:
				lit, err := d.value(col, v)
				if err != nil {
					return "", "", err
				}
				where = append(where, d.ident(col.Name)+" = "+lit)
			}
		}
		if len(where) == 0 {
			return "", "", invalidf("%s has no primary key, so its rows cannot be told apart: change them with a query", c.Table)
		}
		if len(where) != len(c.Key) {
			return "", "", invalidf("the key names a column the table does not have")
		}
		count = "SELECT COUNT(*) FROM " + table + " WHERE " + strings.Join(where, " AND ")
	}
	names := make([]string, 0, len(c.Values))
	for n := range c.Values {
		names = append(names, n)
	}
	slices.Sort(names)
	var left, right, sets []string
	for _, n := range names {
		l, r, err := literal(n, c.Values[n])
		if err != nil {
			return "", "", err
		}
		left, right, sets = append(left, l), append(right, r), append(sets, l+" = "+r)
	}
	switch c.Action {
	case "insert":
		return "INSERT INTO " + table + " (" + strings.Join(left, ", ") + ") VALUES (" + strings.Join(right, ", ") + ")", "", nil
	case "update":
		return "UPDATE " + table + " SET " + strings.Join(sets, ", ") + " WHERE " + strings.Join(where, " AND "), count, nil
	}
	return "DELETE FROM " + table + " WHERE " + strings.Join(where, " AND "), count, nil
}

var errGone = invalidf("that row is gone, or its key changed: reload the table")

func number(rows [][]*string) (int64, error) {
	if len(rows) == 0 || len(rows[len(rows)-1]) == 0 || rows[len(rows)-1][0] == nil {
		return 0, errors.New("the database did not count the rows")
	}
	return strconv.ParseInt(*rows[len(rows)-1][0], 10, 64)
}

func parseInt(s *string) *int64 {
	if s == nil {
		return nil
	}
	n, err := strconv.ParseInt(*s, 10, 64)
	if err != nil || n < 0 {
		return nil
	}
	return &n
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
