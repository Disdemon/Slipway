package dbdata

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ---- MongoDB ----

type mongo struct{}

const mongosh = `mongosh --quiet --username="$MONGO_INITDB_ROOT_USERNAME" --password="$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase=admin --eval "$2"`

// eval runs a script given its input as p, and reads the JSON it prints.
func (mongo) eval(ctx context.Context, run Run, script string, p, into any) error {
	// JSON is JavaScript, and Go escapes what HTML and old engines trip on.
	in, err := json.Marshal(p)
	if err != nil {
		return err
	}
	out, err := exec(ctx, run, mongosh, "", "const p = "+string(in)+";\n"+script)
	if err != nil {
		return err
	}
	return readJSON(out.text, into)
}

func readJSON(text string, into any) error {
	// A warning may come before it.
	i := strings.LastIndex("\n"+text, "\n{")
	if i < 0 || json.Unmarshal([]byte(text[i:]), into) != nil {
		return &Error{firstLines(text)}
	}
	return nil
}

func (m mongo) tables(ctx context.Context, run Run) ([]Table, error) {
	var res struct{ Tables []Table }
	err := m.eval(ctx, run, `const tables = [];
for (const d of db.adminCommand({ listDatabases: 1, nameOnly: true }).databases) {
  if (["admin", "config", "local"].includes(d.name)) continue;
  const at = db.getSiblingDB(d.name);
  for (const c of at.getCollectionInfos()) {
    if (c.name.startsWith("system.") || tables.length >= 500) continue;
    const t = { schema: d.name, name: c.name, kind: c.type === "view" ? "view" : "collection" };
    if (c.type !== "view") t.rows = Number(at.getCollection(c.name).estimatedDocumentCount());
    tables.push(t);
  }
}
print(JSON.stringify({ tables }));`, nil, &res)
	if res.Tables == nil {
		res.Tables = []Table{}
	}
	return res.Tables, err
}

func (m mongo) page(ctx context.Context, run Run, r PageRequest) (Page, error) {
	skip := 0
	if r.After != "" {
		var err error
		if skip, err = strconv.Atoi(r.After); err != nil || skip < 0 {
			return Page{}, invalidf("no such page: %q", r.After)
		}
	}
	filter := "{}"
	if r.Filter != nil && strings.TrimSpace(r.Filter.Value) != "" {
		filter = r.Filter.Value
		var v map[string]any
		if err := json.Unmarshal([]byte(filter), &v); err != nil {
			return Page{}, invalidf(`a filter is a query as JSON, such as {"status": "paid"}`)
		}
	}
	var res struct {
		Docs  []map[string]*string
		Keys  []string
		Total int64
	}
	// A document's fields are the columns, in the order they first appear.
	// Text shows as it is, and everything else as JSON.
	err := m.eval(ctx, run, `const c = db.getSiblingDB(p.db).getCollection(p.name);
const filter = EJSON.parse(p.filter);
const sort = p.sort ? { [p.sort]: p.desc ? -1 : 1 } : {};
const show = (v) => v === null || v === undefined ? null : typeof v === "string" ? v : v._bsontype === "ObjectId" || v._bsontype === "ObjectID" ? v.toString() : v instanceof Date ? v.toISOString() : EJSON.stringify(v);
const keys = [], docs = [];
for (const d of c.find(filter).sort(sort).skip(p.skip).limit(p.limit).maxTimeMS(p.ms).toArray()) {
  const row = {};
  for (const k of Object.keys(d)) {
    if (!keys.includes(k)) keys.push(k);
    const v = show(d[k]);
    row[k] = v === null ? null : [...v].slice(0, p.cell).join("");
  }
  docs.push(row);
}
const total = c.countDocuments(filter, { limit: p.count, maxTimeMS: p.ms });
print(JSON.stringify({ keys, docs, total }));`, map[string]any{"db": r.Schema, "name": r.Table, "filter": filter, "sort": r.Sort, "desc": r.Desc,
		"skip": skip, "limit": PageRows + 1, "cell": maxCell + 1, "count": maxCount + 1, "ms": Timeout.Milliseconds()}, &res)
	if err != nil {
		return Page{}, err
	}
	cols := make([]Column, len(res.Keys))
	for i, k := range res.Keys {
		cols[i] = Column{Name: k, Key: k == "_id", Nullable: k != "_id"}
	}
	rows := make([][]*string, len(res.Docs))
	for i, d := range res.Docs {
		rows[i] = make([]*string, len(cols))
		for j, c := range cols {
			rows[i][j] = d[c.Name]
		}
	}
	page := finish(cols, rows, res.Total, skip)
	page.Editable = false
	return page, nil
}

// ---- Redis ----

type redis struct{}

// redisCLI runs the script $2 in the database $3 with the arguments after.
const redisCLI = `export REDISCLI_AUTH="$REDIS_PASSWORD"; s="$2"; n="$3"; shift 3; exec redis-cli -n "$n" --raw EVAL "$s" 0 "$@"`

func (redis) tables(ctx context.Context, run Run) ([]Table, error) {
	out, err := exec(ctx, run, `export REDISCLI_AUTH="$REDIS_PASSWORD"; exec redis-cli --raw INFO keyspace`, "")
	if err != nil {
		return nil, err
	}
	if !strings.Contains(out.text, "# Keyspace") {
		return nil, &Error{firstLines(out.text)}
	}
	tables := []Table{}
	for _, line := range strings.Split(out.text, "\n") {
		// db0:keys=3,expires=0,avg_ttl=0
		name, rest, ok := strings.Cut(strings.TrimSpace(line), ":keys=")
		if !ok || !strings.HasPrefix(name, "db") {
			continue
		}
		n, _, _ := strings.Cut(rest, ",")
		tables = append(tables, Table{Name: name, Kind: "keys", Rows: parseInt(&n)})
	}
	if len(tables) == 0 {
		zero := int64(0)
		tables = append(tables, Table{Name: "db0", Kind: "keys", Rows: &zero})
	}
	return tables, nil
}

// scan reads keys from a cursor on until there is a page of them, with the
// start of each one's value: never all keys at once, which would hold up a
// large database.
const scan = `local cursor, keys, rounds = ARGV[1], {}, 0
local most, cell = tonumber(ARGV[3]), tonumber(ARGV[4])
repeat
  local r = redis.call('SCAN', cursor, 'MATCH', ARGV[2], 'COUNT', 100)
  cursor = r[1]
  rounds = rounds + 1
  for _, k in ipairs(r[2]) do
    local t = redis.call('TYPE', k)['ok']
    local n, v = 0, ''
    if t == 'string' then
      n = redis.call('STRLEN', k)
      v = redis.call('GETRANGE', k, 0, cell * 4)
    elseif t == 'hash' then
      n = redis.call('HLEN', k)
      v = redis.call('HSCAN', k, 0, 'COUNT', 50)[2]
    elseif t == 'list' then
      n = redis.call('LLEN', k)
      v = redis.call('LRANGE', k, 0, 49)
    elseif t == 'set' then
      n = redis.call('SCARD', k)
      v = redis.call('SSCAN', k, 0, 'COUNT', 50)[2]
    elseif t == 'zset' then
      n = redis.call('ZCARD', k)
      v = redis.call('ZRANGE', k, 0, 49, 'WITHSCORES')
    elseif t == 'stream' then
      n = redis.call('XLEN', k)
      v = redis.call('XREVRANGE', k, '+', '-', 'COUNT', 10)
    end
    if type(v) == 'table' then v = cjson.encode(v) end
    keys[#keys + 1] = {k, t, redis.call('PTTL', k), n, string.sub(v, 1, cell * 4)}
  end
until cursor == '0' or #keys >= most or rounds >= 200
return cjson.encode({cursor = cursor, keys = keys, total = redis.call('DBSIZE')})`

// fields writes a hash, which Redis lists as names and values in turn, as an
// object. One cut short stays as it is.
func fields(list string) string {
	var l []string
	if json.Unmarshal([]byte(list), &l) != nil || len(l)%2 != 0 {
		return list
	}
	var out strings.Builder
	for i, v := range l {
		b, _ := json.Marshal(v)
		out.WriteString([]string{", ", ": "}[i%2])
		out.Write(b)
	}
	return "{" + strings.TrimPrefix(out.String(), ", ") + "}"
}

var redisColumns = []Column{{Name: "key", Key: true}, {Name: "type"}, {Name: "expires in"}, {Name: "size"}, {Name: "value"}}

func (redis) page(ctx context.Context, run Run, r PageRequest) (Page, error) {
	db, err := strconv.ParseUint(strings.TrimPrefix(r.Table, "db"), 10, 16)
	if err != nil {
		return Page{}, invalidf("no such database: %q", r.Table)
	}
	cursor, pattern := "0", "*"
	if r.After != "" {
		if _, err := strconv.ParseUint(r.After, 10, 64); err != nil {
			return Page{}, invalidf("no such page: %q", r.After)
		}
		cursor = r.After
	}
	if r.Filter != nil && r.Filter.Value != "" {
		if pattern = r.Filter.Value; strings.ContainsRune(pattern, 0) {
			return Page{}, invalidf("a pattern has no zero bytes")
		}
		// A word finds the keys it is part of.
		if !strings.ContainsAny(pattern, "*?[") {
			pattern = "*" + pattern + "*"
		}
	}
	out, err := exec(ctx, run, redisCLI, "", scan, strconv.FormatUint(db, 10), cursor, pattern, strconv.Itoa(PageRows), strconv.Itoa(maxCell))
	if err != nil {
		return Page{}, err
	}
	var res struct {
		Cursor string
		// Lua writes an empty list as {}.
		Keys  json.RawMessage
		Total int64
	}
	if err := readJSON(strings.ToValidUTF8(out.text, "\uFFFD"), &res); err != nil {
		return Page{}, err
	}
	var keys [][5]any
	_ = json.Unmarshal(res.Keys, &keys)
	p := Page{Columns: redisColumns, Rows: [][]*string{}}
	for _, k := range keys {
		row := make([]*string, 5)
		for i, v := range k {
			var s string
			switch v := v.(type) {
			case string:
				s = v
			case float64:
				if i == 2 {
					if v < 0 {
						continue // It does not expire.
					}
					s = (time.Duration(v) * time.Millisecond).Round(time.Second).String()
					break
				}
				s = fmt.Sprintf("%.0f", v)
			}
			row[i] = &s
		}
		if row[1] != nil && row[4] != nil && *row[1] == "hash" {
			named := fields(*row[4])
			row[4] = &named
		}
		p.Rows = append(p.Rows, row)
	}
	p.Cut = cut(p.Rows)
	if res.Cursor != "0" {
		p.Next = res.Cursor
	}
	// How many keys match a pattern takes reading them all.
	if pattern == "*" {
		p.Total = &res.Total
	}
	return p, nil
}
