package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"time"
)

// sleepMinutes reads how long a service waits for a visitor before it
// sleeps: "never" is 0.
func sleepMinutes(s string) (int, error) {
	if s == "never" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Minute || d%time.Minute != 0 {
		return 0, fmt.Errorf("%q: use whole minutes or hours, such as 15m or 2h, or never", s)
	}
	return int(d / time.Minute), nil
}

// sleepCommand runs slip service sleep and slip service wake.
func sleepCommand(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("service "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	scope := addScopeFlags(fs)
	var after *string
	if args[0] == "sleep" {
		after = fs.String("after", "", "how long without a visitor, such as 15m or 2h, or never")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("give one service name, after the flags")
	}
	ref := scope.ref(fs.Arg(0))
	if after == nil {
		if err := c.do(http.MethodPost, ref.path("/wake"), nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s is awake.\n", ref)
		return nil
	}
	if *after == "" {
		return errors.New("say how long with --after, such as --after 15m or --after never")
	}
	minutes, err := sleepMinutes(*after)
	if err != nil {
		return err
	}
	if err := c.do(http.MethodPut, ref.path("/sleep"), map[string]int{"after_minutes": minutes}, nil); err != nil {
		return err
	}
	if minutes == 0 {
		fmt.Fprintf(stdout, "%s never sleeps.\n", ref)
		return nil
	}
	fmt.Fprintf(stdout, "%s sleeps after %s without a visitor, and wakes for the next one.\n",
		ref, shortDuration(time.Duration(minutes)*time.Minute))
	return nil
}
