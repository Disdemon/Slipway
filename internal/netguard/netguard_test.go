package netguard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestWhereAddressesLead(t *testing.T) {
	for a, want := range map[string][3]bool{ // public, local, metadata
		"93.184.216.34":          {true, false, false},
		"2606:4700::1111":        {true, false, false},
		"10.0.0.5":               {false, false, false},
		"192.168.1.2":            {false, false, false},
		"fd12:3456::1":           {false, false, false},
		"100.64.1.1":             {false, false, false},
		"127.0.0.1":              {false, true, false},
		"127.8.9.1":              {false, true, false},
		"::1":                    {false, true, false},
		"0.0.0.0":                {false, true, false},
		"0.1.2.3":                {false, true, false},
		"::":                     {false, true, false},
		"::ffff:127.0.0.1":       {false, true, false},
		"169.254.169.254":        {false, true, true},
		"::ffff:169.254.169.254": {false, true, true},
		"fe80::1":                {false, true, true},
		"fd00:ec2::254":          {false, true, true},
		"fd20:ce::254":           {false, true, true},
		"100.100.100.200":        {false, true, true},
		"168.63.129.16":          {false, true, true},
		"192.0.0.192":            {false, true, true},
		"64:ff9b::a9fe:a9fe":     {false, false, false},
		"224.0.0.1":              {false, true, false},
	} {
		ip := netip.MustParseAddr(a)
		if got := [3]bool{Public(ip), Local(ip), Metadata(ip)}; got != want {
			t.Errorf("%s: public, local, metadata = %v, want %v", a, got, want)
		}
	}
}

func TestRefusesAsItDials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	// By name, as a stranger's DNS could say.
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	for name, c := range map[string]Control{"local": NoLocal, "public": OnlyPublic} {
		for _, u := range []string{srv.URL, byName} {
			if _, err := (&http.Client{Transport: Transport(c)}).Get(u); !errors.Is(err, ErrRefused) {
				t.Errorf("%s %s: %v", name, u, err)
			}
		}
	}
	resp, err := (&http.Client{Transport: Transport(NoMetadata)}).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

func TestRedirects(t *testing.T) {
	var got http.Header
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("PRIVATE-TOKEN", "secret")
	resp, err := (&http.Client{CheckRedirect: StayHTTPS}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got == nil || got.Get("PRIVATE-TOKEN") != "" {
		t.Errorf("the token went along: %v", got)
	}
	safe := httptest.NewTLSServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer safe.Close()
	c := safe.Client()
	c.CheckRedirect = StayHTTPS
	if _, err := c.Get(safe.URL); err == nil || !strings.Contains(err.Error(), "not https") {
		t.Errorf("from https to http: %v", err)
	}
}
