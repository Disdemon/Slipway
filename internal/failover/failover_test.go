package failover

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func cluster() Cluster {
	return Cluster{Workload: "shop-db", Service: "db", Domain: "shop.internal", Image: Image("17", "trixie"), KeeperImage: Image("16", "bookworm"),
		Copies: []int{1, 2}, ReplicationPassword: "rep", StatusPassword: "sta"}
}

func database(command ...string) workload.Spec {
	return workload.Spec{Name: "shop-db", Image: "postgres:17", Command: command, Digest: "sha256:" + strings.Repeat("a", 64),
		Env:     map[string]string{"POSTGRES_USER": "app", "POSTGRES_PASSWORD": "pw"},
		Volumes: []workload.Volume{{Name: "shop-db-data", Path: "/var/lib/postgresql/data"}}}
}

func TestCopy(t *testing.T) {
	c := cluster()
	before := database("postgres", "-c", "work_mem=64MB")
	w, err := c.Copy(before, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	if w.Name != "shop-db" || w.Image != "dokforge/postgres-failover:17-trixie-r1" || w.Digest != "" || !slices.Equal(w.Command, nil) {
		t.Fatalf("%+v", w)
	}
	if _, ok := before.Env["DOKFORGE_PATRONI"]; ok {
		t.Fatal("the database's own variables were changed")
	}
	var conf struct {
		Bootstrap  any    `json:"bootstrap"`
		Name       string `json:"name"`
		Scope      string `json:"scope"`
		Postgresql struct {
			DataDir    string            `json:"data_dir"`
			Address    string            `json:"connect_address"`
			Parameters map[string]string `json:"parameters"`
		} `json:"postgresql"`
	}
	if err := json.Unmarshal([]byte(w.Env["DOKFORGE_PATRONI"]), &conf); err != nil {
		t.Fatal(err)
	}
	// With a bootstrap section, Patroni would make a new, empty database.
	if conf.Bootstrap != nil || conf.Name != "db-copy-2" || conf.Scope != "shop-db" || conf.Postgresql.DataDir != "/var/lib/postgresql/data" ||
		conf.Postgresql.Address != "db-copy-2.shop.internal:5432" || conf.Postgresql.Parameters["work_mem"] != "64MB" {
		t.Fatalf("%+v", conf)
	}
	// A new number for the other copy starts neither again.
	c.Copies = []int{2, 3}
	again, _ := c.Copy(before, 2)
	if again.Hash() != w.Hash() {
		t.Fatal("another second copy changes the first")
	}
	if _, err := c.Copy(database("sh", "-c", "postgres"), 1); !errors.Is(err, ErrCommand) {
		t.Fatalf("own command: %v", err)
	}
}

func TestBesideTheCopies(t *testing.T) {
	c := cluster()
	k := c.Keeper(2, 4, true)
	p, waiting := c.Proxy(false), c.Proxy(true)
	for _, w := range []workload.Spec{k, p, waiting} {
		if err := w.Validate(); err != nil {
			t.Errorf("%s: %v", w.Name, err)
		}
	}
	if k.Image != c.KeeperImage || k.Volumes[0].Name != "shop-db-keeper-g4" || k.Env["KEEPER_JOIN"] != "1" ||
		k.Env["KEEPER_OTHERS"] != "http://db-keeper-1.shop.internal:2379,http://db-keeper-3.shop.internal:2379" ||
		strings.Count(k.Env["KEEPER_MEMBERS"], ",") != 2 {
		t.Fatalf("keeper %+v", k)
	}
	conf := p.Env["HAPROXY_CONFIG"]
	if !strings.Contains(conf, "server db-copy-1 db-copy-1.shop.internal:5432\n") || !strings.Contains(conf, "server db-copy-2 ") {
		t.Fatal(conf)
	}
	// Taking the name over makes a new container, which gets it.
	if p.Hash() == waiting.Hash() {
		t.Fatal("a waiting proxy is the same")
	}
}

func TestParameters(t *testing.T) {
	got, err := Parameters([]string{"postgres", "-c", "work_mem=64MB", "-cshared_buffers=1GB", "--max-connections=200"})
	if want := map[string]string{"work_mem": "64MB", "shared_buffers": "1GB", "max_connections": "200"}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("%v, %v", got, err)
	}
	if got, err := Parameters(nil); err != nil || len(got) != 0 {
		t.Fatalf("%v, %v", got, err)
	}
	for _, bad := range [][]string{{"sh"}, {"postgres", "-c"}, {"postgres", "-D", "/x"}, {"postgres", "-c", "x"}} {
		if _, err := Parameters(bad); !errors.Is(err, ErrCommand) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestNamesAndPlaces(t *testing.T) {
	if base, ok := BaseImage(Image("18.1", "trixie")); !ok || base != "postgres:18.1-trixie" {
		t.Fatal(base, ok)
	}
	for _, other := range []string{"postgres:17", "dokforge/postgres-failover:17-trixie", "dokforge/postgres-failover:latest", "x/dokforge/postgres-failover:17-trixie-r1"} {
		if base, ok := BaseImage(other); ok {
			t.Errorf("%s from %s", other, base)
		}
	}
	new18 := workload.Spec{Image: "postgres:18.1", Volumes: []workload.Volume{{Name: "v", Path: "/var/lib/postgresql"}}}
	if d := DataDir(new18); d != "/var/lib/postgresql/18/docker" {
		t.Error(d)
	}
	if d := DataDir(database()); d != "/var/lib/postgresql/data" {
		t.Error(d)
	}
	off := Off(database())
	if err := off.Validate(); err != nil || !slices.Equal(off.Command, []string{"postgres"}) || off.Entrypoint[0] != "bash" {
		t.Fatalf("%+v %v", off, err)
	}
	if sql := PrepareSQL("abc"); strings.Contains(sql, "%!") || strings.Count(sql, "dokforge_copies") != 7 || !strings.Contains(sql, "PASSWORD 'abc'") {
		t.Fatal(sql)
	}
}
