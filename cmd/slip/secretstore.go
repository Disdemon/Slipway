package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// Outside secret stores; see docs/adr/0108-outside-secret-stores.md.

func secretStore(c *client, args []string, stdout, stderr io.Writer) error {
	do := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		do, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("secret-store", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip secret-store [--project P] [--environment E]
       slip secret-store connect --project-id ID --client-id ID [flags]
       slip secret-store sync | disconnect [--project P] [--environment E]

Has an environment's shared secrets come from Infisical. Services use them as
${{shared.NAME}}. Slipway reads them again every five minutes, and deploys the
services that use one that changed. sync does so now.

connect reads the machine identity's client secret from standard input:
  echo $SECRET | slip secret-store connect --project shop --project-id ... --client-id ...

After disconnect the secrets stay as they are, and are changed in Slipway.

Flags:
`)
		fs.PrintDefaults()
	}
	scope := addScopeFlags(fs)
	var address, projectID, environment, path, clientID *string
	if do == "connect" {
		address = fs.String("address", "https://app.infisical.com", "where Infisical is: https://eu.infisical.com in Europe, or your own server")
		projectID = fs.String("project-id", "", "the project's ID in Infisical")
		environment = fs.String("from", "prod", "the environment's slug in Infisical")
		path = fs.String("path", "/", "the folder in Infisical")
		clientID = fs.String("client-id", "", "the machine identity's client ID")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	at := func(path string) string {
		path = projectPath(*scope.project) + path
		if *scope.env != "" {
			path += "?environment=" + url.QueryEscape(*scope.env)
		}
		return path
	}
	var v state.SharedVariables
	switch do {
	case "show":
		if err := c.do(http.MethodGet, at("/shared"), nil, &v); err != nil {
			return err
		}
		if v.Store == nil {
			fmt.Fprintln(stdout, "No secret store is connected. See slip secret-store -h.")
			return nil
		}
	case "connect":
		if *projectID == "" || *clientID == "" {
			return errors.New("connect needs --project-id and --client-id")
		}
		secret, err := readSecret()
		if err != nil {
			return errors.New("give the client secret on standard input, such as: echo $SECRET | slip secret-store connect ...")
		}
		body := map[string]string{"address": *address, "project_id": *projectID, "environment": *environment, "path": *path,
			"client_id": *clientID, "client_secret": secret}
		if err := c.do(http.MethodPut, at("/secret-store"), body, &v); err != nil {
			return err
		}
	case "sync":
		if err := c.do(http.MethodPost, at("/secret-store/sync"), nil, &v); err != nil {
			return err
		}
	case "disconnect":
		if err := c.do(http.MethodDelete, at("/secret-store"), nil, nil); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "disconnected; the secrets stay, and are changed in Slipway from now on")
		return nil
	default:
		fs.Usage()
		return fmt.Errorf("unknown command %q", do)
	}
	if v.Store != nil {
		printStore(stdout, *v.Store)
	}
	return nil
}

func printStore(w io.Writer, s state.SecretStoreView) {
	fmt.Fprintf(w, "Infisical at %s, environment %s, folder %s\n", s.Address, s.Environment, s.Path)
	fmt.Fprintf(w, "Last read: %s\n", s.SyncedAt.Local().Format(time.DateTime))
	if s.Error != "" {
		fmt.Fprintf(w, "Not read since: %s\n", s.Error)
	}
	fmt.Fprintf(w, "Secrets: %s\n", orNone(s.Names))
	for _, l := range s.LeftOut {
		why := map[string]string{
			state.LeftOutName:  "not used: it cannot be the name of a variable",
			state.LeftOutValue: "not used: its value is not text",
			state.LeftOutHere:  "not used: Slipway has its own value",
			state.LeftOutGone:  "gone from Infisical, but still in use, so its last value stays",
		}[l.Why]
		fmt.Fprintf(w, "  %s: %s\n", l.Name, why)
	}
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
