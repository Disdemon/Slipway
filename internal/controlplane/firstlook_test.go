package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/state"
)

func TestLookAtRepository(t *testing.T) {
	files := map[string]string{
		"Dockerfile":         "FROM node:24\nEXPOSE 3000\n",
		".env.example":       "PORT=8080\nJWT_SECRET=changeme\n",
		"docker-compose.yml": "services: {}\n",
		"web/Dockerfile":     "FROM nginxinc/nginx-unprivileged:1\nCOPY . /\n",
		"py/.env.sample":     "PORT=5000\n",
	}
	cp := newControlPlane(t, nil)
	cp.defaultBranch = func(_ context.Context, repo, _ string) (string, error) {
		if strings.Contains(repo, "gone") {
			return "", gitsource.ErrAccess
		}
		return "master", nil
	}
	cp.resolveBranch = func(_ context.Context, _, branch, _ string) (string, error) {
		if branch != "master" {
			return "", errors.New("branch " + branch + " does not exist")
		}
		return strings.Repeat("a", 40), nil
	}
	cp.readRepoFile = func(_ context.Context, _, _, name, _ string) ([]byte, error) {
		if c, ok := files[name]; ok {
			return []byte(c), nil
		}
		return nil, gitsource.ErrNoFile
	}
	asked := 0
	cp.imagePorts = func(_ context.Context, image string, _ *imageauth.Login) ([]string, error) {
		asked++
		if image != "nginxinc/nginx-unprivileged:1" {
			return nil, errors.New("private")
		}
		return []string{"443/tcp", "8080/tcp"}, nil
	}
	ctx := context.Background()
	repo := "https://github.com/acme/shop"

	look, err := cp.LookAtRepository(ctx, state.GitSource{Repository: repo})
	if err != nil || look.Branch != "master" || look.Dockerfile != "Dockerfile" || look.Port != 3000 || look.PortFrom != "Dockerfile" ||
		look.Compose != "docker-compose.yml" || look.VariablesFrom != ".env.example" || len(look.Variables) != 2 || asked != 0 {
		t.Errorf("%+v, %v, asked %d", look, err, asked)
	}
	// Without EXPOSE, the image it starts from says it, and is asked once.
	for range 2 {
		look, err = cp.LookAtRepository(ctx, state.GitSource{Repository: repo, Context: "web"})
		if err != nil || look.Port != 8080 || look.PortFrom != "nginxinc/nginx-unprivileged:1" || look.Compose != "" || look.Variables == nil || asked != 1 {
			t.Errorf("%+v, %v, asked %d", look, err, asked)
		}
	}
	// Without a Dockerfile, the example file does.
	look, err = cp.LookAtRepository(ctx, state.GitSource{Repository: repo, Context: "py", Branch: "master"})
	if err != nil || look.Dockerfile != "" || look.Port != 5000 || look.PortFrom != "py/.env.sample" {
		t.Errorf("%+v, %v", look, err)
	}
	for _, src := range []state.GitSource{{Repository: "nonsense"}, {}, {Repository: repo, Branch: "dev"}, {Repository: repo + "-gone"}, {Repository: state.UploadRepository}} {
		if _, err := cp.LookAtRepository(ctx, src); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%+v: %v", src, err)
		}
	}

	if got, err := cp.LookAtImage(ctx, "nginxinc/nginx-unprivileged:1"); err != nil || got.Port != 8080 {
		t.Errorf("%+v, %v", got, err)
	}
	if got, err := cp.LookAtImage(ctx, "acme/private"); err != nil || got.Port != 0 || !strings.Contains(got.Unavailable, "private") {
		t.Errorf("%+v, %v", got, err)
	}
	if _, err := cp.LookAtImage(ctx, " "); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("no image: %v", err)
	}
	if asked != 2 {
		t.Errorf("asked registries %d times", asked)
	}
}
