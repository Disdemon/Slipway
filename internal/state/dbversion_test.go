package state

import "testing"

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
