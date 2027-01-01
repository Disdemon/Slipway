package dbdata

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// How a database is doing, from the statistics it keeps itself, for the
// Overview tab. See docs/adr/0100-database-overview.md.

// Health is what a database says about itself. What it does not know is nil.
type Health struct {
	Version string `json:"version,omitempty"`
	// Up is how many seconds it has run.
	Up *int64 `json:"up_seconds,omitempty"`
	// Bytes is the size of its data: on disk or, for Redis, in memory.
	Bytes          *int64 `json:"bytes,omitempty"`
	Connections    *int64 `json:"connections,omitempty"`
	MaxConnections *int64 `json:"max_connections,omitempty"`
	// CacheHits is the share of reads, from 0 to 1, that memory answered. For
	// Redis, it is the share of reads that found their key.
	CacheHits *float64 `json:"cache_hits,omitempty"`
	// Running are the statements that have run for a second or more, the
	// longest first.
	Running []RunningQuery `json:"running"`
	// Largest are its largest tables or collections.
	Largest []Table    `json:"largest"`
	Queries QueryStats `json:"queries"`
}

// RunningQuery is a statement that runs now.
type RunningQuery struct {
	Text    string `json:"text"`
	Seconds int64  `json:"seconds"`
	// Waiting is set while another one's lock holds it up.
	Waiting bool `json:"waiting,omitempty"`
	// Idle is set on a transaction somebody left open: nothing runs, but it
	// keeps its locks.
	Idle bool `json:"idle,omitempty"`
}

// QueryStats says where a database's time went.
type QueryStats struct {
	// On is set when the database counts its statements.
	On bool `json:"on"`
	// SlowOnly is set when it only notes those over a limit, SlowMS.
	SlowOnly bool    `json:"slow_only,omitempty"`
	SlowMS   float64 `json:"slow_ms,omitempty"`
	// Since is when the counting began, if known.
	Since *time.Time  `json:"since,omitempty"`
	List  []QueryStat `json:"list"`
}

// QueryStat is one kind of statement: its values are left out.
type QueryStat struct {
	Text    string  `json:"text"`
	Calls   int64   `json:"calls"`
	MeanMS  float64 `json:"mean_ms"`
	MaxMS   float64 `json:"max_ms"`
	TotalMS float64 `json:"total_ms"`
	// Scan is set when it read a whole collection for want of an index.
	Scan bool `json:"scan,omitempty"`
}

const (
	// healthTop is how many statements each way of ranking them gives.
	healthTop = 15
	// healthText is the most characters of a statement that are read.
	healthText = 2000
	// healthRunning is how many running statements are listed.
	healthRunning = 10
	// healthLargest is how many tables are named.
	healthLargest = 6
)

// healthEngine is an engine that says how it is doing.
type healthEngine interface {
	health(ctx context.Context, run Run) (Health, error)
}

// ReadHealth asks a database how it is doing.
func ReadHealth(ctx context.Context, run Run, engine string) (Health, error) {
	e, err := engineOf(engine)
	if err != nil {
		return Health{}, err
	}
	h, err := e.(healthEngine).health(ctx, run)
	if err != nil {
		return Health{}, err
	}
	// The dashboard gets lists, never null.
	h.Running, h.Largest, h.Queries.List = orEmpty(h.Running), orEmpty(h.Largest), orEmpty(h.Queries.List)
	return h, nil
}

func orEmpty[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

func parseFloat(s *string) *float64 {
	if s == nil {
		return nil
	}
	f, err := strconv.ParseFloat(*s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func orZero[T int64 | float64](v *T) T {
	if v == nil {
		return 0
	}
	return *v
}

// share is part of whole, nil without a whole.
func share(part, whole float64) *float64 {
	if whole <= 0 {
		return nil
	}
	v := min(max(part/whole, 0), 1)
	return &v
}

// statsOf reads rows of a statement, its calls, and its mean, longest and
// total time.
func statsOf(rows [][]*string) []QueryStat {
	var out []QueryStat
	for _, r := range rows {
		if len(r) != 5 {
			continue
		}
		out = append(out, QueryStat{Text: strings.TrimSpace(deref(r[0])), Calls: orZero(parseInt(r[1])),
			MeanMS: orZero(parseFloat(r[2])), MaxMS: orZero(parseFloat(r[3])), TotalMS: orZero(parseFloat(r[4]))})
	}
	return out
}

// ranked keeps the statements that are among the first by mean or by total
// time, the longest total first.
func ranked(l []QueryStat) []QueryStat {
	slices.SortFunc(l, func(a, b QueryStat) int { return cmp.Compare(b.MeanMS, a.MeanMS) })
	keep := l
	if len(l) > healthTop {
		rest := slices.Clone(l[healthTop:])
		slices.SortFunc(rest, func(a, b QueryStat) int { return cmp.Compare(b.TotalMS, a.TotalMS) })
		keep = append(slices.Clone(l[:healthTop]), rest[:min(healthTop, len(rest))]...)
	}
	slices.SortStableFunc(keep, func(a, b QueryStat) int { return cmp.Compare(b.TotalMS, a.TotalMS) })
	return keep
}

// ---- PostgreSQL ----

func (p postgres) health(ctx context.Context, run Run) (Health, error) {
	res, err := p.run(ctx, run, []string{
		`SELECT current_setting('server_version'), current_setting('server_version_num')::int,
  extract(epoch FROM now() - pg_postmaster_start_time())::bigint,
  (SELECT sum(pg_database_size(oid))::bigint FROM pg_catalog.pg_database
   WHERE NOT datistemplate AND datallowconn AND (datname <> 'postgres' OR datname = current_database())),
  (SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()),
  current_setting('max_connections')::int,
  (SELECT sum(blks_hit)::float8 FROM pg_catalog.pg_stat_database), (SELECT sum(blks_read)::float8 FROM pg_catalog.pg_stat_database),
  current_setting('shared_preload_libraries') LIKE '%pg_stat_statements%'`,
		fmt.Sprintf(`SELECT left(query, 300), extract(epoch FROM now() - CASE WHEN state LIKE 'idle%%' THEN state_change ELSE query_start END)::bigint,
  coalesce(wait_event_type = 'Lock', false), state LIKE 'idle%%'
FROM pg_catalog.pg_stat_activity
WHERE backend_type = 'client backend' AND state <> 'idle' AND pid <> pg_backend_pid()
  AND now() - CASE WHEN state LIKE 'idle%%' THEN state_change ELSE query_start END >= interval '1 second'
ORDER BY 2 DESC LIMIT %d`, healthRunning),
		fmt.Sprintf(`SELECT n.nspname, c.relname, 'table', c.reltuples::bigint, pg_total_relation_size(c.oid)
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'm') AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
ORDER BY 5 DESC, 2 LIMIT %d`, healthLargest),
	}, false)
	if err != nil {
		return Health{}, err
	}
	if len(res) != 3 || len(res[0].Rows) != 1 || len(res[0].Rows[0]) != 9 {
		return Health{}, &Error{"the database's answer was cut short"}
	}
	r := res[0].Rows[0]
	version, _, _ := strings.Cut(deref(r[0]), " ") // 17.2 (Debian 17.2-1)
	h := Health{Version: version, Up: parseInt(r[2]), Bytes: parseInt(r[3]), Connections: parseInt(r[4]), MaxConnections: parseInt(r[5]),
		Largest: tablesOf(res[2].Rows)}
	hit, read := orZero(parseFloat(r[6])), orZero(parseFloat(r[7]))
	h.CacheHits = share(hit, hit+read)
	for _, q := range res[1].Rows {
		h.Running = append(h.Running, RunningQuery{Text: deref(q[0]), Seconds: orZero(parseInt(q[1])), Waiting: deref(q[2]) == "t", Idle: deref(q[3]) == "t"})
	}
	if deref(r[8]) == "t" {
		h.Queries, err = p.statements(ctx, run, orZero(parseInt(r[1])))
	}
	return h, err
}

// pgWork are the statements an app sends to work with its data. Settings,
// migrations, DokForge's own looks and pg_dump's are left out.
const pgWork = `query ~* '^(\s|/\*.*?\*/|--[^\n]*\n)*(select|insert|update|delete|merge|with|call|execute)\y'
    AND query !~* 'pg_catalog|\ypg_\w+|information_schema'`

// statements reads pg_stat_statements. Its view covers the whole server from
// any database, so it is made in the one named postgres: the app's own, its
// dumps and the Data tab never see it.
func (p postgres) statements(ctx context.Context, run Run, version int64) (QueryStats, error) {
	most, total := "max_exec_time", "total_exec_time"
	if version < 130000 {
		most, total = "max_time", "total_time"
	}
	since := "SELECT NULL"
	if version >= 140000 {
		since = "SELECT extract(epoch FROM stats_reset)::bigint FROM pg_stat_statements_info"
	}
	top := func(by string) string {
		return fmt.Sprintf(`(SELECT * FROM work ORDER BY %s DESC LIMIT %d)`, by, healthTop)
	}
	res, err := p.runIn(ctx, run, "postgres", []string{
		"CREATE EXTENSION IF NOT EXISTS pg_stat_statements",
		since,
		// One statement has a row for each user and database.
		fmt.Sprintf(`WITH work AS (
  SELECT left(min(query), %d) AS text, sum(calls)::bigint AS calls, sum(%[3]s) / sum(calls) AS mean, max(%[2]s) AS most, sum(%[3]s) AS total
  FROM pg_stat_statements WHERE calls > 0 AND %[4]s
  GROUP BY dbid, queryid)
%[5]s UNION %[6]s`, healthText, most, total, pgWork, top("mean"), top("total")),
	}, true)
	if err != nil {
		return QueryStats{}, err
	}
	out := QueryStats{On: true}
	if len(res) != 3 {
		return out, nil
	}
	if len(res[1].Rows) == 1 {
		if s := parseInt(res[1].Rows[0][0]); s != nil {
			at := time.Unix(*s, 0).UTC()
			out.Since = &at
		}
	}
	out.List = ranked(statsOf(res[2].Rows))
	return out, nil
}

// ---- MySQL and MariaDB ----

const mySystem = "'mysql', 'sys', 'information_schema', 'performance_schema'"

func (m mysql) health(ctx context.Context, run Run) (Health, error) {
	stats := []string{"Uptime", "Threads_connected", "Innodb_buffer_pool_read_requests", "Innodb_buffer_pool_reads"}
	res, err := m.run(ctx, run, []string{
		"SELECT @@version, @@max_connections, @@performance_schema",
		"SHOW GLOBAL STATUS WHERE Variable_name IN ('" + strings.Join(stats, "', '") + "')",
		"SELECT SUM(data_length + index_length) FROM information_schema.tables WHERE table_schema NOT IN (" + mySystem + ")",
		`SELECT LEFT(info, 300), time, state LIKE '%lock%' FROM information_schema.processlist
WHERE command NOT IN ('Sleep', 'Daemon') AND command NOT LIKE 'Binlog Dump%' AND info IS NOT NULL AND time >= 1 AND id <> CONNECTION_ID()
ORDER BY time DESC LIMIT ` + strconv.Itoa(healthRunning),
		fmt.Sprintf(`SELECT '', table_name, 'table', table_rows, data_length + index_length FROM information_schema.tables
WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' ORDER BY 5 DESC, 2 LIMIT %d`, healthLargest),
	}, false)
	if err != nil {
		return Health{}, err
	}
	if len(res) != 5 || len(res[0].Rows) != 1 || len(res[0].Rows[0]) != 3 {
		return Health{}, &Error{"the database's answer was cut short"}
	}
	r := res[0].Rows[0]
	version, _, _ := strings.Cut(deref(r[0]), "-") // 11.8.2-MariaDB-ubu2404
	h := Health{Version: version, MaxConnections: parseInt(r[1]), Largest: tablesOf(res[4].Rows)}
	status := map[string]*int64{}
	for _, v := range res[1].Rows {
		if len(v) == 2 {
			status[strings.ToLower(deref(v[0]))] = parseInt(v[1])
		}
	}
	h.Up = status["uptime"]
	if n := status["threads_connected"]; n != nil {
		others := max(*n-1, 0) // Not this one.
		h.Connections = &others
	}
	asked, missed := float64(orZero(status["innodb_buffer_pool_read_requests"])), float64(orZero(status["innodb_buffer_pool_reads"]))
	h.CacheHits = share(asked-missed, asked)
	if len(res[2].Rows) == 1 {
		size := orZero(parseInt(res[2].Rows[0][0]))
		h.Bytes = &size
	}
	for _, q := range res[3].Rows {
		h.Running = append(h.Running, RunningQuery{Text: deref(q[0]), Seconds: orZero(parseInt(q[1])), Waiting: deref(q[2]) == "1"})
	}
	if on := deref(r[2]); on == "1" || on == "ON" {
		if h.Queries, err = m.statements(ctx, run); err != nil {
			return h, err
		}
		if h.Up != nil {
			// It counts from its start.
			at := time.Now().Add(-time.Duration(*h.Up) * time.Second).UTC().Truncate(time.Second)
			h.Queries.Since = &at
		}
	}
	return h, nil
}

func (m mysql) statements(ctx context.Context, run Run) (QueryStats, error) {
	top := func(by string) string {
		return fmt.Sprintf(`(SELECT LEFT(digest_text, %d), count_star, avg_timer_wait / 1e9, max_timer_wait / 1e9, sum_timer_wait / 1e9
FROM performance_schema.events_statements_summary_by_digest
WHERE count_star > 0 AND schema_name NOT IN (%s)
  AND digest_text REGEXP '^[(]?[[:space:]]*(SELECT|INSERT|UPDATE|DELETE|REPLACE|WITH|CALL)[[:space:]]'
  AND digest_text NOT LIKE '%%information_schema%%' AND digest_text NOT LIKE '%%performance_schema%%'
  AND digest_text NOT LIKE '%%dokforge%%' AND digest_text NOT LIKE 'SELECT SQL_NO_CACHE%%' AND digest_text NOT LIKE 'SELECT @@%%'
ORDER BY %s DESC LIMIT %d)`, healthText, mySystem, by, healthTop)
	}
	res, err := m.run(ctx, run, []string{top("avg_timer_wait") + "\nUNION\n" + top("sum_timer_wait")}, false)
	if err != nil {
		return QueryStats{}, err
	}
	out := QueryStats{On: true}
	if len(res) == 1 {
		out.List = ranked(statsOf(res[0].Rows))
	}
	return out, nil
}

// ---- MongoDB ----

// mongoSlowMS is from when on MongoDB notes an operation in its log, unless
// its settings say otherwise.
const mongoSlowMS = 100

// health reads what MongoDB notes in any case: its counters, what runs, and
// the slow operations among the last lines of its log. Their values stay
// there: only the names of fields leave the container.
func (m mongo) health(ctx context.Context, run Run) (Health, error) {
	var res struct {
		Health
		Slow []QueryStat `json:"slow"`
	}
	err := m.eval(ctx, run, `const own = (name) => ["admin", "config", "local"].includes(name);
const s = db.adminCommand({ serverStatus: 1 });
const cache = (s.wiredTiger && s.wiredTiger.cache) || {};
const asked = Number(cache["pages requested from the cache"] || 0), read = Number(cache["pages read into cache"] || 0);
const out = { version: s.version, up_seconds: Math.floor(Number(s.uptime)), connections: Math.max(0, Number(s.connections.current) - 1),
  max_connections: Number(s.connections.current) + Number(s.connections.available), running: [], largest: [], slow: [] };
if (asked > 0) out.cache_hits = Math.max(0, 1 - read / asked);
const dbs = db.adminCommand({ listDatabases: 1 }).databases.filter((d) => !own(d.name));
out.bytes = dbs.reduce((n, d) => n + Number(d.sizeOnDisk), 0);
let looked = 0;
for (const d of dbs) for (const c of db.getSiblingDB(d.name).getCollectionInfos({ type: "collection" })) {
  if (c.name.startsWith("system.") || ++looked > 200) continue;
  const st = db.getSiblingDB(d.name).getCollection(c.name).stats();
  out.largest.push({ schema: d.name, name: c.name, kind: "collection", rows: Number(st.count), bytes: Number(st.storageSize) + Number(st.totalIndexSize) });
}
out.largest.sort((a, b) => b.bytes - a.bytes);
out.largest = out.largest.slice(0, p.largest);
const fields = (o) => "{" + Object.keys(o || {}).map((k) => Array.isArray(o[k]) && k.startsWith("$") ? k + ": [" + o[k].map(fields).join(", ") + "]" : k).join(", ") + "}";
const say = (c, ns) => {
  const op = Object.keys(c || {})[0] || "";
  const name = ns.slice(ns.indexOf(".") + 1);
  if (op === "getMore") return say(c.originatingCommand || {}, ns);
  let t = op + " " + name;
  if (op === "aggregate") return t + " [" + (c.pipeline || []).map((s) => Object.keys(s)[0] + (s.$match ? " " + fields(s.$match) : "")).join(", ") + "]";
  const q = c.filter || c.query || c.q || (c.updates && c.updates[0] && c.updates[0].q) || (c.deletes && c.deletes[0] && c.deletes[0].q);
  if (q) t += " " + fields(q);
  if (c.sort) t += " sort " + fields(c.sort);
  return t;
};
for (const o of db.getSiblingDB("admin").aggregate([{ $currentOp: { allUsers: true } }]).toArray()) {
  if (!o.active || !(Number(o.secs_running) >= 1) || !o.ns || own(o.ns.split(".")[0]) || !["query", "insert", "update", "remove", "getmore", "command"].includes(o.op)) continue;
  out.running.push({ text: say(o.command, o.ns), seconds: Number(o.secs_running), waiting: !!o.waitingForLock });
}
out.running.sort((a, b) => b.seconds - a.seconds);
out.running = out.running.slice(0, p.running);
const slow = new Map();
for (const line of db.adminCommand({ getLog: "global" }).log) {
  if (!line.includes('"Slow query"')) continue;
  let a;
  try { a = JSON.parse(line).attr } catch (e) { continue }
  if (!a || !a.ns || own(a.ns.split(".")[0]) || !a.command) continue;
  const c = a.originatingCommand || a.command;
  if (!Object.keys(c).length || c.hello || c.isMaster) continue;
  const text = say(c, a.ns).slice(0, p.text), ms = Number(a.durationMillis);
  const q = slow.get(text) || { text, calls: 0, mean_ms: 0, max_ms: 0, total_ms: 0 };
  q.calls++; q.total_ms += ms; q.max_ms = Math.max(q.max_ms, ms); q.mean_ms = q.total_ms / q.calls;
  if (String(a.planSummary || "").includes("COLLSCAN")) q.scan = true;
  slow.set(text, q);
}
out.slow = [...slow.values()];
print(JSON.stringify(out));`, map[string]int{"largest": healthLargest, "running": healthRunning, "text": healthText}, &res)
	if err != nil {
		return Health{}, err
	}
	h := res.Health
	h.Queries = QueryStats{On: true, SlowOnly: true, SlowMS: mongoSlowMS, List: ranked(res.Slow)}
	return h, nil
}

// ---- Redis ----

// redisHealth gives what INFO says, and the commands Redis noted as slow. Of
// those, only the command and its key leave the container.
const redisHealth = `local out = {info = redis.call('INFO', 'all'), slow = {}}
local ok, slow = pcall(redis.call, 'SLOWLOG', 'GET', 128)
if ok and type(slow) == 'table' and not slow.err then
  for i, e in ipairs(slow) do
    out.slow[#out.slow + 1] = {e[3], string.sub(e[4][1] or '', 1, 40), string.sub(e[4][2] or '', 1, 200)}
  end
end
return cjson.encode(out)`

// redisSlowMS is from when on Redis notes a command, unless its settings say
// otherwise.
const redisSlowMS = 10

var redisDigits = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F-]{27}|[0-9a-f]{16,}|\d+`)

func (redis) health(ctx context.Context, run Run) (Health, error) {
	out, err := exec(ctx, run, redisCLI, "", redisHealth, "0")
	if err != nil {
		return Health{}, err
	}
	var res struct {
		Info string
		Slow json.RawMessage
	}
	if err := readJSON(strings.ToValidUTF8(out.text, "\uFFFD"), &res); err != nil {
		return Health{}, err
	}
	info := map[string]*string{}
	for line := range strings.Lines(res.Info) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			info[k] = &v
		}
	}
	h := Health{Version: deref(info["redis_version"]), Up: parseInt(info["uptime_in_seconds"]), Bytes: parseInt(info["used_memory"]),
		MaxConnections: parseInt(info["maxclients"])}
	if n := parseInt(info["connected_clients"]); n != nil {
		others := max(*n-1, 0) // Not this one.
		h.Connections = &others
	}
	found, missed := orZero(parseFloat(info["keyspace_hits"])), orZero(parseFloat(info["keyspace_misses"]))
	h.CacheHits = share(found, found+missed)

	// Lua writes an empty list as {}.
	var slow [][3]any
	_ = json.Unmarshal(res.Slow, &slow)
	kinds := map[string]*QueryStat{}
	var list []string
	for _, e := range slow {
		micros, _ := e[0].(float64)
		command, _ := e[1].(string)
		key, _ := e[2].(string)
		command = strings.ToUpper(command)
		switch command {
		case "EVAL", "SCRIPT", "FUNCTION":
			key = "" // A script, not a key.
		case "PSYNC", "SYNC", "SAVE", "BGSAVE", "BGREWRITEAOF", "INFO", "SLOWLOG", "CONFIG", "DEBUG", "AUTH", "HELLO", "ACL", "CLIENT":
			continue // DokForge's backups, or about Redis itself.
		}
		text := strings.TrimSpace(command + " " + redisDigits.ReplaceAllString(key, "*"))
		q := kinds[text]
		if q == nil {
			q = &QueryStat{Text: text}
			kinds[text] = q
			list = append(list, text)
		}
		q.Calls++
		q.TotalMS += micros / 1000
		q.MaxMS = max(q.MaxMS, micros/1000)
		q.MeanMS = q.TotalMS / float64(q.Calls)
	}
	h.Queries = QueryStats{On: true, SlowOnly: true, SlowMS: redisSlowMS}
	for _, text := range list {
		h.Queries.List = append(h.Queries.List, *kinds[text])
	}
	h.Queries.List = ranked(h.Queries.List)
	return h, nil
}
