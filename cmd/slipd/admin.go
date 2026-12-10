package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/state"
)

const adminUsage = `usage: slipd admin [flags] create --email EMAIL
       slipd admin [flags] password --email EMAIL

create    makes an owner account, while the server has none
password  sets a new password and ends the account's sessions and API tokens

The password is read from the terminal, or from standard input when it is
not a terminal.
`

// runAdmin manages accounts from the control plane's host (ADR-008).
func runAdmin(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("slipd admin", flag.ExitOnError)
	var db dbConfig
	db.register(fs)
	fs.StringVar(&db.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "data directory, for --dev-postgres (env SLIPD_DATA_DIR)")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), adminUsage+"\nFlags:\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		fs.Usage()
		os.Exit(2)
	}
	cmd := fs.Arg(0)
	sub := flag.NewFlagSet("slipd admin "+cmd, flag.ExitOnError)
	email := sub.String("email", "", "the account's email address")
	_ = sub.Parse(fs.Args()[1:])
	if (cmd != "create" && cmd != "password") || *email == "" || sub.NArg() != 0 {
		fs.Usage()
		os.Exit(2)
	}

	password, err := readPassword(os.Stdin, os.Stderr, cmd == "create")
	if err != nil {
		return err
	}
	ctx := context.Background()
	store, closeDB, err := openDatabase(ctx, db, logger)
	if err != nil {
		return err
	}
	defer closeDB()
	m, err := state.NewMigrator(store.Pool())
	if err != nil {
		return err
	}
	if _, err := m.Up(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	svc, err := auth.New(ctx, store, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	switch cmd {
	case "create":
		u, err := svc.CreateUser(ctx, *email, password, true)
		if errors.Is(err, auth.ErrSetupDone) {
			return errors.New("the server already has an account; to reset its password, use slipd admin password")
		}
		if err != nil {
			return err
		}
		fmt.Printf("Created %s. Sign in to the dashboard, or run: slip login\n", u.Email)
	case "password":
		u, err := svc.SetPassword(ctx, *email, password)
		if errors.Is(err, state.ErrNotFound) {
			return fmt.Errorf("no account has the email %s", *email)
		}
		if err != nil {
			return err
		}
		fmt.Printf("Set a new password for %s and ended its sessions and API tokens.\n", u.Email)
	}
	return nil
}

// readPassword reads a password from a terminal, without echo and twice
// when confirm is set, or one line from a pipe.
func readPassword(in *os.File, prompt io.Writer, confirm bool) (string, error) {
	if !term.IsTerminal(int(in.Fd())) {
		line, err := bufio.NewReader(io.LimitReader(in, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		pw := strings.TrimRight(line, "\r\n")
		return pw, auth.CheckPassword(pw)
	}
	ask := func(label string) (string, error) {
		fmt.Fprint(prompt, label)
		b, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(prompt)
		return string(b), err
	}
	pw, err := ask(fmt.Sprintf("Password (at least %d characters): ", auth.MinPasswordLength))
	if err != nil {
		return "", err
	}
	if err := auth.CheckPassword(pw); err != nil {
		return "", err
	}
	if confirm {
		again, err := ask("Password again: ")
		if err != nil {
			return "", err
		}
		if again != pw {
			return "", errors.New("the passwords do not match")
		}
	}
	return pw, nil
}
