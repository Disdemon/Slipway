package docker

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestCreateContainerLimitsLogs(t *testing.T) {
	driver, asked := "json-file", 0
	var got struct{ HostConfig HostConfig }
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		if noImage(w, r) {
			return
		}
		if r.URL.Path == "/v1.44/info" {
			asked++
			_, _ = io.WriteString(w, `{"LoggingDriver":"`+driver+`"}`)
			return
		}
		got.HostConfig = HostConfig{}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"c1"}`)
	})
	create := func(cfg ContainerConfig) *LogConfig {
		t.Helper()
		if _, err := c.CreateContainer(t.Context(), "web", cfg); err != nil {
			t.Fatal(err)
		}
		return got.HostConfig.LogConfig
	}
	if l := create(ContainerConfig{}); l != nil || asked != 0 {
		t.Errorf("not asked to limit logs: %+v", l)
	}
	c.LimitLogs = true
	for range 2 {
		if l := create(ContainerConfig{}); l == nil || l.Type != "json-file" || l.Config["max-size"] != "10m" || l.Config["max-file"] != "3" {
			t.Errorf("logs are not limited: %+v", l)
		}
	}
	if asked != 1 {
		t.Errorf("asked for the driver %d times", asked)
	}
	if l := create(ContainerConfig{HostConfig: HostConfig{LogConfig: &LogConfig{Type: "none"}}}); l.Type != "none" {
		t.Errorf("a container's own settings were replaced: %+v", l)
	}
	// Someone chose another driver for the server.
	driver, c.logDriver = "journald", ""
	if l := create(ContainerConfig{}); l != nil {
		t.Errorf("the server's own driver was replaced: %+v", l)
	}
}
