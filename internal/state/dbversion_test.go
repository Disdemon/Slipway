package state

import (
	"fmt"
	"testing"
)

func TestDatabaseVersions(t *testing.T) {
	for v, want := range map[string]int{"17": 17, "18.1": 18, "18-alpine": 18, "18.7-alpine": 18, "8.0": 8, "": 0, "x": 0} {
		if got := major(v); got != want {
			t.Errorf("major(%q) = %d, not %d", v, got, want)
		}
	}
	for v, want := range map[string]string{
		"17-alpine": "/var/lib/postgresql/data",
		// Its image refuses to start with a volume at .../data.
		"18": "/var/lib/postgresql", "18-alpine": "/var/lib/postgresql", "18.7-alpine": "/var/lib/postgresql",
	} {
		if got := (Database{Engine: EnginePostgres, Version: v}).DataPath(); got != want {
			t.Errorf("postgres %s keeps its data in %s, not %s", v, got, want)
		}
	}
	for _, c := range []struct {
		from, to string
		ok       bool
	}{
		{"17-alpine", "17.6-alpine", true}, {"17", "17.6", true},
		{"17-alpine", "18-alpine", false}, {"17", "18", false}, {"17", "17-alpine", false}, {"17-alpine", "17", false},
	} {
		err := checkDatabaseChange(&Database{Engine: EnginePostgres, Version: c.from}, &Database{Engine: EnginePostgres, Version: c.to})
		if (err == nil) != c.ok {
			t.Errorf("%s to %s: %v", c.from, c.to, err)
		}
	}
}

func TestNewerVersions(t *testing.T) {
	tags := []string{"latest", "18", "18.1", "17", "17.6", "16", "19beta1", "18-alpine", "19", "18.1-alpine", "20261201", "8", "8.4", "9", "9.5", "9.5.1", "8.0"}
	for _, c := range []struct{ engine, version, want string }{
		{EnginePostgres, "17", "[19 18]"}, {EnginePostgres, "17-alpine", "[18-alpine]"}, {EnginePostgres, "19", "[]"},
		{EngineMongoDB, "7", "[]"},
	} {
		if got := fmt.Sprint(Database{Engine: c.engine, Version: c.version}.NewerVersions(tags)); got != c.want {
			t.Errorf("%s %s can move to %s, not %s", c.engine, c.version, got, c.want)
		}
	}
	if got := fmt.Sprint(Database{Engine: EngineMySQL, Version: "8.4"}.NewerVersions([]string{"8", "8.4", "9", "9.5", "9.4", "9.5.1", "8.0", "lts"})); got != "[9 9.5 9.4]" {
		t.Errorf("mysql 8.4 can move to %s", got)
	}
}
