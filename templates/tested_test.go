package templates

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const wikiMeta = `title = "Wiki"
description = "A wiki."
category = "Docs"
website = "https://example.com"
notes = "Open {{domain}}."

[check]
path = "/"
`

func wikiAt(tag string) string {
	return "[services.wiki]\nimage = \"example/wiki:" + tag + "\"\ndomains = [\"{{domain}}:80\"]\n"
}

func wikiFS(meta, tag string) fstest.MapFS {
	return fstest.MapFS{"wiki/template.toml": {Data: []byte(meta)}, "wiki/dokforge.toml": {Data: []byte(wikiAt(tag))}}
}

// images lists what a list of templates runs, by name.
func images(list []Template) string {
	var out []string
	for _, t := range list {
		out = append(out, t.Name+"="+strings.Join(t.Images, ","))
	}
	return strings.Join(out, " ")
}

func TestNewest(t *testing.T) {
	v1, v2, v3 := Digest(wikiMeta, wikiAt("1.0")), Digest(wikiMeta, wikiAt("2.0")), Digest(wikiMeta, wikiAt("3.0"))
	at := func(tag string) Template {
		res, err := Load(wikiFS(wikiMeta, tag))
		if err != nil {
			t.Fatal(err)
		}
		return res[0]
	}
	published := at("2.0")
	published.Replaces = []string{v1}
	for _, tc := range []struct {
		name    string
		builtin []Template
		want    string
	}{
		{"an update since the release", []Template{at("1.0")}, v2},
		{"the same", []Template{at("2.0")}, v2},
		{"DokForge was upgraded and the fetched one is older", []Template{at("3.0")}, v3},
		{"an app this release does not have", nil, v2},
	} {
		got := Newest(tc.builtin, []Template{published})
		if len(got) != 1 || got[0].Digest != tc.want {
			t.Errorf("%s: %s", tc.name, images(got))
		}
	}
	if got := Newest([]Template{at("1.0")}, nil); len(got) != 1 || got[0].Digest != v1 {
		t.Errorf("nothing published: %s", images(got))
	}
}

func TestPublishTested(t *testing.T) {
	v1, v2 := Digest(wikiMeta, wikiAt("1.0")), Digest(wikiMeta, wikiAt("2.0"))
	history := func(digests ...string) func(string) ([]string, error) {
		return func(string) ([]string, error) { return digests, nil }
	}
	publish := func(tag string, before []byte, passed []string, had ...string) []byte {
		t.Helper()
		index, _, err := PublishTested(wikiFS(wikiMeta, tag), "Tested", before, passed, history(had...))
		if err != nil {
			t.Fatal(err)
		}
		return index
	}
	holds := func(index []byte, want string) {
		t.Helper()
		res, err := LoadTested(index)
		if err != nil || len(res.Skipped) > 0 {
			t.Fatal(err, res.Skipped)
		}
		if got := images(res.Templates); got != want {
			t.Fatalf("published %q, want %q", got, want)
		}
	}
	if got := publish("1.0", nil, nil, v1); !strings.Contains(string(got), `"templates": []`) {
		t.Fatalf("published without a test: %s", got)
	}
	one := publish("1.0", nil, []string{"wiki"}, v1)
	holds(one, "wiki=example/wiki:1.0")
	// The new one fails its test: people keep what they have.
	holds(publish("2.0", one, nil, v2, v1), "wiki=example/wiki:1.0")
	two := publish("2.0", one, []string{"wiki"}, v2, v1)
	holds(two, "wiki=example/wiki:2.0")
	// A slower run, for an earlier commit, does not take it back.
	holds(publish("1.0", two, []string{"wiki"}, v1), "wiki=example/wiki:2.0")
	res, _ := LoadTested(two)
	if w := res.Templates[0]; w.Tier != TierVerified || w.Catalogue != "" || !slices.Equal(w.Replaces, []string{v1}) {
		t.Fatalf("%+v", w)
	}
	// Going back to an older version is an update too.
	back := publish("1.0", two, []string{"wiki"}, v1, v2, v1)
	holds(back, "wiki=example/wiki:1.0")
	if res, _ := LoadTested(back); !slices.Equal(res.Templates[0].Replaces, []string{v2}) {
		t.Fatalf("replaces %v", res.Templates[0].Replaces)
	}
}

// A template that needs a newer DokForge waits for the upgrade: one that says
// so, and one with a setting this DokForge does not know.
func TestLoadTestedNeedsNewer(t *testing.T) {
	for _, tc := range []struct {
		needs, version string
		out            bool
	}{
		{"v0.6.0", "v0.5.0", true}, {"v0.6.0", "v0.6.0", false}, {"v0.6.0", "v0.10.0", false}, {"v0.6.0", "dev", false},
	} {
		index, err := BuildIndex(wikiFS("needs = \""+tc.needs+"\"\n"+wikiMeta, "1.0"), "Tested", "")
		if err != nil {
			t.Fatal(err)
		}
		res, err := LoadTested(index)
		res = res.For(tc.version)
		if err != nil || (len(res.Templates) == 0) != tc.out || (len(res.Skipped) == 1) != tc.out {
			t.Errorf("needs %s on %s: %+v %v", tc.needs, tc.version, res, err)
		}
	}
	if _, err := Load(wikiFS("needs = \"0.6\"\n"+wikiMeta, "1.0")); err == nil {
		t.Error("needs = 0.6 is taken")
	}
	fsys := wikiFS(wikiMeta, "1.0")
	fsys["wiki/dokforge.toml"].Data = append(fsys["wiki/dokforge.toml"].Data, "tomorrow = true\n"...)
	index, err := BuildIndex(fsys, "Tested", "")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := LoadTested(index); err != nil || len(res.Templates) != 0 || len(res.Skipped) != 1 {
		t.Errorf("a setting from the future: %+v %v", res, err)
	}
}

func TestOpenPublished(t *testing.T) {
	raw, _ := json.Marshal(Published{Version: 1, Index: "{\"a\": \"<é>\"}\n", Signature: json.RawMessage(`{"s":1}`)})
	index, sig, err := OpenPublished(raw)
	if err != nil || string(index) != "{\"a\": \"<é>\"}\n" || string(sig) != `{"s":1}` {
		t.Fatalf("%s %s %v", index, sig, err)
	}
	for _, bad := range []string{"", "[]", `{"version":2,"index":"x","signature":{}}`, `{"version":1,"index":"x"}`, `{"version":1,"signature":{}}`} {
		if _, _, err := OpenPublished([]byte(bad)); err == nil {
			t.Errorf("%q is taken", bad)
		}
	}
}
