package convert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/registry"
)

// Pins gives images that name no version the one their tag has now, so that
// everybody who deploys the template runs the same, and finds out which
// images are gone.
type Pins struct {
	known  map[string]string
	failed map[string]error
}

// Look finds out what the tags of images stand for now, many at once.
func (p *Pins) Look(images []string) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 12)
	d := registry.NewDigests(nil)
	slices.Sort(images)
	for _, image := range slices.Compact(images) {
		if p.known[image] != "" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			got, err := d.Digest(ctx, image, nil)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				p.failed[image] = err
				return
			}
			if Floating(image) {
				p.known[image] = got
			}
		})
	}
	wg.Wait()
}

// Pin is an image with the version to run, or an error if there is none.
func (p *Pins) Pin(image string) (string, error) {
	if d := p.known[image]; d != "" {
		return image + "@" + d, nil
	}
	if errors.Is(p.failed[image], registry.ErrNoImage) {
		return "", fmt.Errorf("its image %s is not public any more", image)
	}
	if !Floating(image) {
		return image, nil
	}
	return "", fmt.Errorf("the version of %s could not be looked up", image)
}

// Floating reports whether an image names no version of its own.
func Floating(image string) bool {
	if strings.Contains(image, "@") {
		return false
	}
	tag := ""
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		tag = image[i+1:]
	}
	return tag == "" || tag == "latest" || strings.HasSuffix(tag, "-latest")
}

// ReadPins reads the versions pinned before, if there are any.
func ReadPins(file string) (*Pins, error) {
	p := &Pins{known: map[string]string{}, failed: map[string]error{}}
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &p.known)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

// Write keeps them for the next time.
func (p *Pins) Write(file string) error {
	raw, err := json.MarshalIndent(p.known, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(file, append(raw, '\n'), 0o644)
}
