package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// Turning the other platform on a shared server off, and deleting it. See
// docs/adr/0124-removing-the-other-platform.md.

// platformWait is how long that may take.
var platformWait = 15 * time.Minute

type oldApp struct {
	Name     string     `json:"name"`
	Part     string     `json:"part"`
	Running  bool       `json:"running"`
	Volumes  []string   `json:"volumes"`
	Folders  []string   `json:"folders"`
	Project  string     `json:"project"`
	Service  string     `json:"service"`
	CopiedAt *time.Time `json:"copied_at"`
	Note     string     `json:"note"`
}

func (a oldApp) String() string {
	if a.Part != "" {
		return a.Name + "/" + a.Part
	}
	return a.Name
}

// copied is that all it keeps came over.
func (a oldApp) copied() bool { return a.Service != "" && a.CopiedAt != nil && a.Note == "" }

type oldPlatformInfo struct {
	Title  string     `json:"title"`
	Off    *time.Time `json:"off"`
	Doing  string     `json:"doing"`
	Failed string     `json:"failed"`
	Gone   bool       `json:"gone"`
	Kept   []string   `json:"kept"`
	Apps   []oldApp   `json:"apps"`
	Core   []oldApp   `json:"core"`
	Folder string     `json:"folder"`
}

func platformPath(id string) string {
	return "/api/v1/nodes/" + url.PathEscape(id) + "/beside/platform"
}

func oldPlatform(c *client, id string) (oldPlatformInfo, error) {
	var p oldPlatformInfo
	err := c.do(http.MethodGet, platformPath(id), nil, &p)
	return p, err
}

func (p oldPlatformInfo) print(stdout io.Writer) error {
	if p.Gone {
		fmt.Fprintf(stdout, "%s was deleted from this server.\n", p.Title)
		for _, k := range p.Kept {
			fmt.Fprintf(stdout, "  Left: %s\n", k)
		}
		return nil
	}
	if p.Off != nil {
		fmt.Fprintf(stdout, "%s is turned off since %s.\n\n", p.Title, p.Off.Local().Format(time.DateTime))
	}
	if p.Failed != "" {
		fmt.Fprintf(stdout, "%s\n\n", p.Failed)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "APP\tSTATE\tHERE\tDATA")
	for _, a := range p.Apps {
		state, here, data := "stopped", "only there", "none"
		if a.Running {
			state = "running"
		}
		if a.Service != "" {
			here = a.Project + "/" + a.Service
		}
		switch {
		case len(a.Volumes)+len(a.Folders) == 0:
		case a.CopiedAt == nil:
			data = "not copied"
		case a.Note != "":
			data = "copied, but: " + a.Note
		default:
			data = "copied " + a.CopiedAt.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", a, state, here, data)
	}
	return tw.Flush()
}

// changePlatform returns once it is done.
func changePlatform(c *client, id string, change map[string]any, stderr io.Writer) error {
	if err := c.do(http.MethodPost, platformPath(id), change, nil); err != nil {
		return err
	}
	fmt.Fprintln(stderr, "This can take a few minutes...")
	var last error
	for end := time.Now().Add(platformWait); time.Now().Before(end); time.Sleep(besidePoll) {
		var p oldPlatformInfo
		if p, last = oldPlatform(c, id); last != nil || p.Doing != "" {
			continue
		}
		if p.Failed != "" {
			return errors.New(p.Failed)
		}
		return nil
	}
	return fmt.Errorf("it is not done yet (%v); look again with slip nodes beside --platform %s", last, id)
}

func turnOff(c *client, id string, yes bool, stdout, stderr io.Writer) error {
	p, err := oldPlatform(c, id)
	if err != nil {
		return err
	}
	var only []string
	for _, a := range p.Apps {
		if a.Service == "" && a.Running {
			only = append(only, a.String())
		}
	}
	if len(only) > 0 && !yes {
		return fmt.Errorf("these run only at %s and stop too: %s. Move them first, or add --yes", p.Title, strings.Join(only, ", "))
	}
	if err := changePlatform(c, id, map[string]any{"do": "off"}, stderr); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is turned off, and nothing was deleted. Start it again with --turn-on. If nothing is missing in a few days: --delete.\n", p.Title)
	return nil
}

func deletePlatform(c *client, id string, data, yes bool, stdout, stderr io.Writer) error {
	p, err := oldPlatform(c, id)
	if err != nil {
		return err
	}
	if p.Gone {
		return p.print(stdout)
	}
	// Only what came over, or is the platform's own, goes with --data.
	volumes, kept := []string{}, []string{}
	folder := data
	for _, a := range slices.Concat(p.Core, p.Apps) {
		own := slices.ContainsFunc(p.Core, func(x oldApp) bool { return x.String() == a.String() })
		if own || a.copied() {
			volumes = append(volumes, a.Volumes...)
			continue
		}
		kept = append(kept, a.Volumes...)
		if slices.ContainsFunc(a.Folders, func(f string) bool { return strings.HasPrefix(f+"/", p.Folder+"/") }) {
			folder = false
		}
	}
	volumes = slices.DeleteFunc(volumes, func(v string) bool { return !data || slices.Contains(kept, v) })
	if !yes {
		say := "Its data stays."
		if data {
			say = fmt.Sprintf("%d volumes go with it.", len(volumes))
			if folder {
				say += " So does its folder " + p.Folder + "."
			}
			if len(kept) > 0 {
				say += fmt.Sprintf(" %d stay, as they were not copied completely.", len(kept))
			}
		}
		return fmt.Errorf("this deletes %s and all it runs on the server, for good. %s Add --yes to do it", p.Title, say)
	}
	if err := changePlatform(c, id, map[string]any{"do": "delete", "volumes": volumes, "folder": folder}, stderr); err != nil {
		return err
	}
	if p, err = oldPlatform(c, id); err != nil {
		return err
	}
	return p.print(stdout)
}
