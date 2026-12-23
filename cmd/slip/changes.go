package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

type heldChange struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Action string `json:"action"`
	From   string `json:"from"`
	To     string `json:"to"`
	Secret bool   `json:"secret"`
	Note   string `json:"note"`
	By     string `json:"by"`
}

type heldChanges struct {
	Revision string `json:"revision"`
	Count    int    `json:"count"`
	Services []struct {
		Name    string       `json:"name"`
		Shared  bool         `json:"shared"`
		Changes []heldChange `json:"changes"`
		Problem string       `json:"problem"`
	} `json:"services"`
	Effects []struct {
		Name    string `json:"name"`
		Deploys bool   `json:"deploys"`
		Builds  bool   `json:"builds"`
		Note    string `json:"note"`
	} `json:"effects"`
}

// changesCommand shows, deploys and discards the changes held for review.
func changesCommand(c *client, args []string, stdout, stderr io.Writer) error {
	action := "show"
	if len(args) > 0 && (args[0] == "compare" || args[0] == "copy") {
		return copyChangesCommand(c, args[0], args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "deploy" || args[0] == "discard") {
		action, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("changes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip changes [--project P] [--environment E]
       slip changes deploy [--project P] [--environment E] [--message TEXT]
       slip changes discard [--project P] [--environment E] [SERVICE]
       slip changes compare | copy --from ENV ...   (see slip changes copy -h)

Settings changed in the dashboard wait there to be reviewed. This shows them
and what deploying them would do, deploys them all together, or discards
them: all of an environment's, or those of one service. The other commands of
slip deploy at once.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	var message *string
	if action == "deploy" {
		message = fs.String("message", "", "what the deploy is for, shown in its history")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 && (action != "discard" || fs.NArg() > 1) {
		fs.Usage()
		return errors.New("changes takes no such argument")
	}
	ref := scope.ref("")
	path := func(end string, q url.Values) string {
		if ref.env != "" {
			q.Set("environment", ref.env)
		}
		p := "/api/v1/projects/" + url.PathEscape(ref.project) + "/changes" + end
		if len(q) > 0 {
			p += "?" + q.Encode()
		}
		return p
	}
	var out heldChanges
	switch action {
	case "deploy":
		if err := c.do(http.MethodPost, path("/deploy", url.Values{}), map[string]string{"message": *message}, &out); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s deployed.\n", count(out.Count, "change"))
		printEffects(stdout, out)
	case "discard":
		if err := c.do(http.MethodPost, path("/discard", url.Values{}), map[string]string{"service": fs.Arg(0)}, &out); err != nil {
			return err
		}
		if out.Count > 0 {
			fmt.Fprintf(stdout, "Discarded. %s still waiting.\n", count(out.Count, "change"))
		} else {
			fmt.Fprintln(stdout, "Discarded. No changes are waiting.")
		}
	default:
		if err := c.do(http.MethodGet, path("", url.Values{"check": {"true"}}), nil, &out); err != nil {
			return err
		}
		if out.Count == 0 {
			fmt.Fprintln(stdout, "No changes are waiting.")
			return nil
		}
		for _, svc := range out.Services {
			name := svc.Name
			if svc.Shared {
				name = "shared variables"
			}
			fmt.Fprintln(stdout, name)
			for _, ch := range svc.Changes {
				fmt.Fprintln(stdout, "  "+changeLine(ch))
			}
			if svc.Problem != "" {
				fmt.Fprintf(stdout, "  cannot be deployed: %s\n", svc.Problem)
			}
		}
		printEffects(stdout, out)
	}
	return nil
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

func changeLine(ch heldChange) string {
	sign := map[string]string{"add": "+", "remove": "-"}[ch.Action]
	if sign == "" {
		sign = "~"
	}
	line := sign + " " + ch.Name
	switch {
	case ch.Secret:
		line += " (secret)"
	case ch.Kind == "file":
		line += " (file)"
	case ch.Action == "change" && ch.From != ch.To:
		line += ": " + ch.From + " → " + ch.To
	case ch.Action == "add":
		line += ": " + ch.To
	}
	if ch.Note != "" {
		line += ", " + ch.Note
	}
	if ch.By != "" {
		line += "  [" + ch.By + "]"
	}
	return line
}

func printEffects(w io.Writer, h heldChanges) {
	for _, e := range h.Effects {
		what := "no restart"
		switch {
		case e.Builds:
			what = "builds and deploys"
		case e.Deploys:
			what = "deploys"
		}
		if e.Note != "" {
			what += ", " + e.Note
		}
		fmt.Fprintf(w, "%s: %s\n", e.Name, what)
	}
}
