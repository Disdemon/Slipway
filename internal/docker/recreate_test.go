package docker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// A network that a clean-up deleted is made again as it was, and with other
// addresses if another one has its own by now.
func TestANetworkIsMadeAgain(t *testing.T) {
	for name, taken := range map[string]bool{"its addresses are free": false, "another network has them": true} {
		var made []string
		there, gone := "", false
		c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/v1.44")
			body, _ := io.ReadAll(r.Body)
			switch {
			case path == "/containers/app/json":
				fmt.Fprint(w, `{"Id":"abc123","Name":"/app","Config":{"Image":"alpine","Hostname":"abc"},"HostConfig":{"NetworkMode":"wiki_default"},
					"NetworkSettings":{"Networks":{"wiki_default":{"Aliases":["app","abc"],"IPAMConfig":{"IPv4Address":"172.30.0.9"},"NetworkID":"old"}}}}`)
			case path == "/networks/wiki_default" && !gone:
				fmt.Fprint(w, `{"Name":"wiki_default","Id":"old","Created":"2026-01-01T00:00:00Z","Scope":"local","Driver":"bridge","EnableIPv4":true,"EnableIPv6":false,
					"IPAM":{"Driver":"default","Options":null,"Config":[{"Subnet":"172.30.0.0/16","Gateway":"172.30.0.1"}]},"Options":{"a":"b"},
					"Labels":{"com.docker.compose.project":"wiki"},"Containers":{}}`)
			case path == "/networks/wiki_default" && there != "":
				fmt.Fprintf(w, `{"Id":%q}`, there)
			case path == "/networks/create" && taken && strings.Contains(string(body), "172.30"):
				made = append(made, string(body))
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"Pool overlaps with other one on this address space"}`)
			case path == "/networks/create":
				made, there = append(made, string(body)), "new"
				fmt.Fprint(w, `{"Id":"new"}`)
			case path == "/networks/wiki_default/disconnect", path == "/networks/wiki_default/connect":
				made = append(made, path[strings.LastIndex(path, "/")+1:]+" "+string(body))
			default:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"no such thing"}`)
			}
		})
		spec, err := c.ContainerSpec(t.Context(), "app")
		if err != nil {
			t.Fatal(name, err)
		}
		// Nothing is done to what is as it was.
		if err := c.Reattach(t.Context(), "app", spec); err != nil || made != nil {
			t.Errorf("%s: %v, and did %q", name, err, made)
		}
		gone = true
		if err := c.Reattach(t.Context(), "app", spec); err != nil {
			t.Fatal(name, err)
		}
		network := `{"Name":"wiki_default","Driver":"bridge","EnableIPv4":true,"EnableIPv6":false,"Internal":false,"Attachable":false,"IPAM":{"Driver":"default"%s},"Options":{"a":"b"},"Labels":{"com.docker.compose.project":"wiki"}}`
		want := []string{fmt.Sprintf(network, `,"Config":[{"Subnet":"172.30.0.0/16","Gateway":"172.30.0.1"}]`)}
		if taken {
			want = append(want, fmt.Sprintf(network, ""))
		}
		want = append(want, `disconnect {"Container":"app","Force":true}`,
			`connect {"Container":"app","EndpointConfig":{"Aliases":["app"],"IPAMConfig":{"IPv4Address":"172.30.0.9"}}}`)
		if !slices.Equal(made, want) {
			t.Errorf("%s: did\n%s\nwant\n%s", name, strings.Join(made, "\n"), strings.Join(want, "\n"))
		}
	}
}

// Docker tells the address it gave on a swarm's network as if it had been asked
// for. Asking for it again would be wrong once something else has it.
func TestAnAddressOfASwarmIsNotKept(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/v1.44") {
		case "/containers/app/json":
			fmt.Fprint(w, `{"Id":"abc","Name":"/app","NetworkSettings":{"Networks":{"dokploy-network":{"IPAMConfig":{"IPv4Address":"10.0.1.4"}},"own":{"IPAMConfig":{"IPv4Address":"172.30.0.9"}}}}}`)
		case "/networks/dokploy-network":
			fmt.Fprint(w, `{"Driver":"overlay","Scope":"swarm","Attachable":true}`)
		default:
			fmt.Fprint(w, `{"Driver":"bridge","Scope":"local"}`)
		}
	})
	raw, err := c.ContainerSpec(t.Context(), "app")
	if err != nil {
		t.Fatal(err)
	}
	var spec containerSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Addresses) != 1 || spec.Addresses["own"] == nil || !spec.Made["dokploy-network"].Attachable || len(spec.Networks) != 2 {
		t.Errorf("%s", raw)
	}
}

// What an agent wrote down before it kept the networks still works.
func TestRecreateFromAnOldSpec(t *testing.T) {
	var body struct {
		Hostname         string
		NetworkingConfig struct {
			EndpointsConfig map[string]map[string]any
		}
	}
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch path := strings.TrimPrefix(r.URL.Path, "/v1.44"); {
		case strings.HasPrefix(path, "/images/"):
			fmt.Fprint(w, `{}`)
		case path == "/containers/create":
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			fmt.Fprint(w, `{"Id":"new"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"no such network"}`)
		}
	})
	id, err := c.Recreate(t.Context(), json.RawMessage(`{"name":"proxy","config":{"Image":"traefik","Hostname":"p"},"host_config":{"NetworkMode":"bridge"},"networks":{"bridge":null,"dokploy-network":["proxy"]}}`))
	if err != nil || id != "new" || body.Hostname != "p" || len(body.NetworkingConfig.EndpointsConfig) != 2 {
		t.Errorf("%q %v %+v", id, err, body)
	}
}
