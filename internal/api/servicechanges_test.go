package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/controlplane"
	"github.com/Disdemon/DokForge/internal/state"
)

func (f *fakeControlPlane) SetServiceDomain(_ context.Context, project, env, name string, d state.Domain) (controlplane.ServiceView, error) {
	f.serviceChanges = append(f.serviceChanges, "domain "+project+"/"+env+"/"+name+" "+d.Host)
	if d.Port != 3000 {
		return controlplane.ServiceView{}, controlplane.ErrInvalidArgument
	}
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) RemoveServiceDomain(_ context.Context, project, env, name, host string) (controlplane.ServiceView, error) {
	f.serviceChanges = append(f.serviceChanges, "remove "+project+"/"+env+"/"+name+" "+host)
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) SetImage(ctx context.Context, project, env, name, image string) (controlplane.ServiceView, error) {
	if state.Holding(ctx, true) {
		image += " held"
	}
	f.serviceChanges = append(f.serviceChanges, "image "+project+"/"+env+"/"+name+" "+image)
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) ChangeSettings(_ context.Context, project, env, name string, ch state.SettingsChange) (controlplane.ServiceView, error) {
	raw, _ := json.Marshal(ch)
	f.serviceChanges = append(f.serviceChanges, "settings "+project+"/"+env+"/"+name+" "+string(raw))
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) SetFile(_ context.Context, project, env, name string, c state.FileChange) (controlplane.ServiceView, error) {
	f.serviceChanges = append(f.serviceChanges, "file "+project+"/"+env+"/"+name+" "+c.Path+" "+c.Content)
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) RemoveFile(_ context.Context, project, env, name, path string) (controlplane.ServiceView, error) {
	f.serviceChanges = append(f.serviceChanges, "remove file "+project+"/"+env+"/"+name+" "+path)
	return controlplane.ServiceView{}, nil
}

func (f *fakeControlPlane) FreeDomain(_ context.Context, project, _, name string) (controlplane.FreeDomain, error) {
	return controlplane.FreeDomain{Host: name + "-" + project + ".203-0-113-7.sslip.io"}, nil
}

func TestServiceChanges(t *testing.T) {
	const base = "/api/v1/projects/shop/services/web"
	f := &fakeControlPlane{}
	for _, c := range []struct {
		method, url, body string
		want              int
	}{
		{http.MethodPut, base + "/domains/a.example.com?environment=staging", `{"port":3000}`, http.StatusOK},
		{http.MethodPut, base + "/domains/a.example.com", `{"port":0}`, http.StatusBadRequest},
		{http.MethodPut, base + "/domains/a.example.com", `{"host":"b"}`, http.StatusBadRequest},
		{http.MethodDelete, base + "/domains/a.example.com", "", http.StatusOK},
		{http.MethodPut, base + "/image", `{"image":"app:2"}`, http.StatusOK},
		{http.MethodPatch, base + "/settings", `{"command":"npm start","volumes":[]}`, http.StatusOK},
		{http.MethodPatch, base + "/settings", `{"command":"a && b"}`, http.StatusOK},
		{http.MethodPatch, base + "/settings", `{"image":"x"}`, http.StatusBadRequest},
		{http.MethodPut, base + "/files", `{"path":"/etc/app.conf","content":"a","secret":true}`, http.StatusOK},
		{http.MethodDelete, base + "/files?path=/etc/app.conf", "", http.StatusOK},
		{http.MethodGet, base + "/free-domain", "", http.StatusOK},
	} {
		rec := serve(t, f, c.method, c.url, c.body)
		if rec.Code != c.want {
			t.Errorf("%s %s %s: %d %s", c.method, c.url, c.body, rec.Code, rec.Body)
		}
		if strings.HasSuffix(c.url, "free-domain") && !strings.Contains(rec.Body.String(), `"host":"web-shop.203-0-113-7.sslip.io"`) {
			t.Errorf("free domain: %s", rec.Body)
		}
	}
	want := "domain shop/staging/web a.example.com|domain shop//web a.example.com|remove shop//web a.example.com|image shop//web app:2|" +
		`settings shop//web {"Command":["npm","start"],"Entrypoint":null,"User":null,"Container":null,"Health":null,"MemoryBytes":null,"CPUMillis":null,"MemoryReserved":null,"CPUReserved":null,"Volumes":[],"Ports":null,"Once":null,"KeepRunning":false,"Site":null,"RunContainer":false,"Trace":null,"NoTrace":false,"WaitFor":null,"StopFirst":null}|` +
		`settings shop//web {"Command":["/bin/sh","-c","a \u0026\u0026 b"],"Entrypoint":null,"User":null,"Container":null,"Health":null,"MemoryBytes":null,"CPUMillis":null,"MemoryReserved":null,"CPUReserved":null,"Volumes":null,"Ports":null,"Once":null,"KeepRunning":false,"Site":null,"RunContainer":false,"Trace":null,"NoTrace":false,"WaitFor":null,"StopFirst":null}|` +
		"file shop//web /etc/app.conf a|remove file shop//web /etc/app.conf"
	if got := strings.Join(f.serviceChanges, "|"); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
