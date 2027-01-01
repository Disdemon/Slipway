package docker

import (
	"io"
	"net/http"
	"testing"
	"time"
)

func TestContainerEvents(t *testing.T) {
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/v1.44/events" || q.Get("since") != "1700000000" ||
			q.Get("filters") != `{"event":["die","oom"],"label":["dokforge.node=n1"],"type":["container"]}` {
			t.Errorf("asked %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"Type":"container","Action":"oom","Actor":{"ID":"c1","Attributes":{"dokforge.workload":"web"}},"time":1700000001,"timeNano":1700000001000000005}
{"Type":"container","Action":"die","Actor":{"ID":"c1","Attributes":{"exitCode":"137","dokforge.workload":"web"}},"time":1700000001,"timeNano":1700000001000000009}
`)
	})
	var got []Event
	err := c.ContainerEvents(t.Context(), "dokforge.node=n1", []string{"die", "oom"}, time.Unix(1700000000, 0), func(e Event) { got = append(got, e) })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Action != "oom" || got[1].Attributes["exitCode"] != "137" || got[1].ID != "c1" ||
		!got[1].At.Equal(time.Unix(1700000001, 9)) {
		t.Errorf("got %+v", got)
	}
}
