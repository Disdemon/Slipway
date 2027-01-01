package controlplane

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/discover"
	"github.com/Disdemon/DokForge/internal/firstlook"
	"github.com/Disdemon/DokForge/internal/gitsource"
	"github.com/Disdemon/DokForge/internal/imageauth"
	"github.com/Disdemon/DokForge/internal/state"
)

// lookTimeout bounds a look into a repository or an image: somebody waits
// for it with a form open.
const lookTimeout = 20 * time.Second

// RepositoryLook is what a repository says about how to run it. What it does
// not say is left out. See docs/adr/0089-first-ten-minutes.md.
type RepositoryLook struct {
	Repository string `json:"repository"`
	// Branch is the one asked for, or the one the repository starts on.
	Branch string `json:"branch"`
	// Dockerfile is the path of its Dockerfile; without one, the build
	// finds out itself what the app is.
	Dockerfile string `json:"dockerfile,omitempty"`
	// Port is where the app answers, and PortFrom the file or image that
	// says so.
	Port     int    `json:"port,omitempty"`
	PortFrom string `json:"port_from,omitempty"`
	// Variables are those in VariablesFrom: its example of a .env file or,
	// without one, its Compose file.
	Variables     []firstlook.Variable `json:"variables"`
	VariablesFrom string               `json:"variables_from,omitempty"`
	// Compose is the path of its Compose file, and Databases the engines of
	// the databases that runs.
	Compose   string   `json:"compose,omitempty"`
	Databases []string `json:"databases,omitempty"`
}

// ImageLook is what an image says about how to run it. Unavailable says why
// there is nothing when its registry could not be asked.
type ImageLook struct {
	Image       string `json:"image"`
	Port        int    `json:"port,omitempty"`
	Unavailable string `json:"unavailable,omitempty"`
}

// LookAtRepository reads what a repository says about how to run it, for
// whoever is about to deploy it.
func (cp *ControlPlane) LookAtRepository(ctx context.Context, src state.GitSource) (RepositoryLook, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()
	unnamed := strings.TrimSpace(src.Branch) == ""
	git, err := src.Normalized()
	if err != nil {
		return RepositoryLook{}, &invalidArgError{err}
	}
	if git.Uploaded() {
		return RepositoryLook{}, invalidArg("give the repository to look at")
	}
	token, err := cp.gitToken(ctx, "", git)
	if err != nil {
		return RepositoryLook{}, err
	}
	if unnamed {
		if git.Branch, err = cp.defaultBranch(ctx, git.Repository, token); err != nil {
			if errors.Is(err, gitsource.ErrAccess) {
				return RepositoryLook{}, invalidArg("There is no repository at %s, or it is private", git.Repository)
			}
			return RepositoryLook{}, invalidArg("Could not read %s: %v", git.Repository, err)
		}
	}
	commit, err := cp.resolve(ctx, git, token)
	if err != nil {
		return RepositoryLook{}, err
	}
	key := strings.Join([]string{"look", git.Repository, git.Branch, commit, git.Context, git.Dockerfile}, "\x00")
	return discover.Remember(cp.discover, key, func() (RepositoryLook, error) {
		return cp.lookAt(ctx, git, commit, token), nil
	})
}

func (cp *ControlPlane) lookAt(ctx context.Context, git state.GitSource, commit, token string) RepositoryLook {
	look := RepositoryLook{Repository: git.Repository, Branch: git.Branch, Variables: []firstlook.Variable{}}
	dockerfile := path.Join(git.Context, git.Dockerfile)
	names := []string{dockerfile}
	for _, n := range firstlook.ExampleFiles {
		names = append(names, path.Join(git.Context, n))
	}
	if git.Context == "" {
		names = append(names, state.ComposeFileNames...)
	}
	files := make([][]byte, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			if b, err := cp.readRepoFile(ctx, git.Repository, commit, n, token); err == nil {
				files[i] = append([]byte{}, b...)
			}
		})
	}
	wg.Wait()
	first := func(from, to int) (string, []byte) {
		for i := from; i < to; i++ {
			if files[i] != nil {
				return names[i], files[i]
			}
		}
		return "", nil
	}
	compose := 1 + len(firstlook.ExampleFiles)
	var file firstlook.ComposeFile
	if name, content := first(compose, len(names)); name != "" {
		file = firstlook.ReadCompose(content)
		look.Compose, look.Databases = name, file.Databases
	}
	if name, content := first(1, compose); name != "" {
		look.VariablesFrom = name
		look.Variables = append(look.Variables, firstlook.ReadVariables(content)...)
		if look.Port = firstlook.PortOf(look.Variables); look.Port != 0 {
			look.PortFrom = name
		}
	} else if len(file.Variables) > 0 {
		look.Variables, look.VariablesFrom = file.Variables, look.Compose
	}
	if look.Port == 0 && file.Port != 0 {
		look.Port, look.PortFrom = file.Port, look.Compose
	}
	if files[0] == nil || git.BuildWith() == state.BuilderRailpack {
		return look
	}
	look.Dockerfile = dockerfile
	d := firstlook.ReadDockerfile(files[0])
	switch {
	case len(d.Ports) > 0:
		look.Port, look.PortFrom = d.Ports[0], dockerfile
	case look.Port == 0 && d.Base != "" && d.Base != "scratch":
		if port, err := cp.imagePort(ctx, d.Base); err == nil && port != 0 {
			look.Port, look.PortFrom = port, d.Base
		}
	}
	return look
}

// LookAtImage reads what an image says about how to run it.
func (cp *ControlPlane) LookAtImage(ctx context.Context, image string) (ImageLook, error) {
	image = strings.TrimSpace(image)
	if image == "" || strings.ContainsAny(image, " \t\r\n") || len(image) > 500 {
		return ImageLook{}, invalidArg("give an image, such as nginx:1.29")
	}
	look := ImageLook{Image: image}
	port, err := cp.imagePort(ctx, image)
	if err != nil {
		look.Unavailable = err.Error()
	}
	look.Port = port
	return look, nil
}

// imagePort is the port an image says its app answers on, or 0.
func (cp *ControlPlane) imagePort(ctx context.Context, image string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout/2)
	defer cancel()
	return discover.Remember(cp.discover, "ports\x00"+image, func() (int, error) {
		var login *imageauth.Login
		logins, err := cp.registryLogins(ctx)
		if err != nil {
			return 0, err
		}
		if l, ok := imageauth.For(logins, image); ok {
			login = &l
		}
		ports, err := cp.imagePorts(ctx, image, login)
		if err != nil {
			return 0, errors.New("could not ask what port it answers on: " + err.Error())
		}
		if likely := firstlook.ReadPorts(ports); len(likely) > 0 {
			return likely[0], nil
		}
		return 0, nil
	})
}
