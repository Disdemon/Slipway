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
	"time"

	"golang.org/x/term"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/controlplane"
	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/pki"
	"github.com/Disdemon/Slipway/internal/state"
)

const adminUsage = `usage: slipd admin [flags] create --email EMAIL
       slipd admin [flags] password --email EMAIL
       slipd admin [flags] join-token

create      makes an owner account, while the server has none
password    sets a new password and ends the account's sessions and API tokens
join-token  prints a join token for one server, valid for an hour; the
            installer uses it to join the control plane's own server

The password is read from the terminal, or from standard input when it is
not a terminal.
`

// runAdmin manages accounts from the control plane's host (ADR-008).
func runAdmin(args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("slipd admin", flag.ExitOnError)
	var db dbConfig
	var keyFile string
	db.register(fs)
	fs.StringVar(&db.dataDir, "data-dir", envOr("SLIPD_DATA_DIR", defaultDataDir()), "data directory, for --dev-postgres (env SLIPD_DATA_DIR)")
	masterKeyFlag(fs, &keyFile)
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
	if cmd == "join-token" {
		if fs.NArg() != 1 {
			fs.Usage()
			os.Exit(2)
		}
		return adminJoinToken(db, logger)
	}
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
	if err := unlockSecrets(ctx, store, masterKeyPath(keyFile, db.dataDir), logger); err != nil {
		return err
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

// adminJoinToken stores and prints a join token. It needs the CA slipd makes
// on its first start, so slipd must have run once.
func adminJoinToken(db dbConfig, logger *slog.Logger) error {
	ca, err := pki.LoadCA(db.dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no cluster CA in %s: start slipd once first", db.dataDir)
	}
	if err != nil {
		return err
	}
	ctx := context.Background()
	store, closeDB, err := openDatabase(ctx, db, logger)
	if err != nil {
		return err
	}
	defer closeDB()
	tok, err := jointoken.Generate(ca.Fingerprint())
	if err != nil {
		return err
	}
	now := time.Now()
	if err := store.AddJoinToken(ctx, state.JoinToken{ID: tok.ID, SecretHash: jointoken.HashSecret(tok.Secret),
		CreatedAt: now, ExpiresAt: now.Add(controlplane.DefaultTokenTTL), UsesLeft: 1}); err != nil {
		return err
	}
	fmt.Println(tok.String())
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
