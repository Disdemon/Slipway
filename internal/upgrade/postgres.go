package upgrade

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PostgresImage is the Postgres that DokForge keeps its own data in. Upgrades
// move a server's to it; deploy/install.sh starts new ones from it. Only the
// minor version may change here: another major version, or another Debian,
// needs the data written anew.
const PostgresImage = "postgres:17.11-trixie"

// How deploy/install.sh runs it.
const (
	postgresContainer = "dokforge-postgres"
	postgresEnv       = "/etc/dokforge/postgres.env"
	postgresAsMade    = `["postgres"] dokforge-postgres:/var/lib/postgresql/data {"5432/tcp":[{"HostIp":"127.0.0.1","HostPort":"5439"}]}`
)

// RunningPostgres is the image DokForge's own Postgres runs from on this server,
// which has pg_dump too and need not be downloaded.
func RunningPostgres(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "container", "inspect", "--format", "{{.Config.Image}}", postgresContainer).Output()
	if image := strings.TrimSpace(string(out)); err == nil && image != "" {
		return image
	}
	return PostgresImage
}

// postgresOf asks a new dokd for its PostgresImage. One from before there was
// such a thing has none. Tests replace it.
var postgresOf = func(ctx context.Context, binary string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, "upgrade", "postgres-image").Output()
	image := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(image, "postgres:") || strings.ContainsAny(image, " \n") {
		return ""
	}
	return image
}

// haveImages downloads the Postgres images the plan needs, if they are not on
// the server. Without the newer one, Postgres stays as it is.
func (a *applier) haveImages(ctx context.Context) error {
	if err := a.haveImage(ctx, a.p.PostgresImage); err != nil {
		return err
	}
	if a.p.Postgres == "" {
		return nil
	}
	if err := a.haveImage(ctx, a.p.Postgres); err != nil {
		if ctx.Err() != nil {
			return err
		}
		fmt.Fprintln(a.log, "DokForge's Postgres stays on its version:", err)
		a.p.Postgres = ""
	}
	return nil
}

func (a *applier) haveImage(ctx context.Context, image string) error {
	if _, err := a.sys.Output(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image); err == nil {
		return nil
	}
	a.say("Downloading " + image)
	pull, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := a.sys.Run(pull, nil, "docker", "pull", "--quiet", image); err != nil {
		return fmt.Errorf("could not download %s: %w", image, err)
	}
	return nil
}

func (a *applier) postgres(ctx context.Context) bool {
	err := a.movePostgres(ctx)
	if err == nil {
		err = a.next(stepInstall)
	}
	if err == nil {
		return false
	}
	if a.cutOff(ctx) {
		return true
	}
	// dokd is still the old one, and keeps trying to reach its database.
	_ = a.start(ctx)
	a.finish(ctx, StateFailed, err.Error())
	return true
}

// movePostgres moves DokForge's own Postgres to the image the release names, if
// that only fixes what runs: the same major version on the same Debian, whose
// files both can read. The old container is kept until the new one answers.
// It returns an error only if Postgres is down after it.
func (a *applier) movePostgres(ctx context.Context) error {
	old := postgresContainer + "-previous"
	if a.exists(ctx, old) {
		// Cut off part way the last time. Both use the same volume, so nothing
		// is lost by going back; the next upgrade tries again.
		return a.oldPostgres(ctx, old)
	}
	if a.p.Postgres == "" || !a.exists(ctx, postgresContainer) {
		return nil
	}
	if why := a.keepPostgres(ctx); why != "" {
		if why != "-" {
			fmt.Fprintln(a.log, "DokForge's Postgres stays as it is:", why)
		}
		return nil
	}
	a.say("Moving DokForge's own Postgres to " + a.p.Postgres)
	err := a.sys.Run(ctx, nil, "docker", "stop", "--time", "60", postgresContainer)
	if err == nil {
		err = a.sys.Run(ctx, nil, "docker", "rename", postgresContainer, old)
	}
	if err == nil {
		err = a.sys.Run(ctx, nil, "docker", "run", "-d", "--name", postgresContainer, "--restart", "unless-stopped",
			"--log-driver", "json-file", "--log-opt", "max-size=10m", "--log-opt", "max-file=3", "--oom-score-adj", "-500",
			"--env-file", postgresEnv, "-v", "dokforge-postgres:/var/lib/postgresql/data", "-p", "127.0.0.1:5439:5432", a.p.Postgres)
	}
	if err == nil {
		err = a.postgresAnswers(ctx)
	}
	if err == nil {
		_ = a.sys.Run(ctx, nil, "docker", "rm", old)
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	fmt.Fprintln(a.log, "The newer Postgres did not work, so the one before comes back:", err)
	return a.oldPostgres(ctx, old)
}

// keepPostgres says why Postgres must not be moved, "-" if it need not be, or
// "" if it may.
func (a *applier) keepPostgres(ctx context.Context) string {
	made, err := a.sys.Output(ctx, "docker", "container", "inspect", "--format",
		`{{json .Config.Cmd}} {{range .Mounts}}{{.Name}}:{{.Destination}} {{end}}{{json .HostConfig.PortBindings}}`, postgresContainer)
	if err != nil || made != postgresAsMade {
		return "its container is not as the installer makes it"
	}
	if _, err := os.Stat(postgresEnvFile); err != nil {
		return err.Error()
	}
	has, err := a.sys.Output(ctx, "docker", "exec", postgresContainer, "postgres", "--version")
	if err != nil {
		return "its version is not known: " + err.Error()
	}
	gets, err := a.sys.Output(ctx, "docker", "run", "--rm", a.p.Postgres, "postgres", "--version")
	if err != nil {
		return a.p.Postgres + " does not start: " + err.Error()
	}
	return samePostgres(has, gets)
}

// postgresEnvFile is postgresEnv, which tests put elsewhere.
var postgresEnvFile = postgresEnv

// postgres (PostgreSQL) 17.6 (Debian 17.6-1.pgdg13+1)
var postgresVersion = regexp.MustCompile(`PostgreSQL\) (\d+)\.(\d+) .*pgdg(\d+)\+`)

// samePostgres compares what two Postgres say of their version, and answers
// like keepPostgres. Another Debian sorts text in another way, which breaks
// indexes that are there.
func samePostgres(has, gets string) string {
	h, g := postgresVersion.FindStringSubmatch(has), postgresVersion.FindStringSubmatch(gets)
	if h == nil || g == nil {
		return fmt.Sprintf("cannot tell %q and %q apart", has, gets)
	}
	if h[1] != g[1] || h[3] != g[3] {
		return fmt.Sprintf("it is Postgres %s on Debian %s, and the release has %s on %s", h[1], h[3], g[1], g[3])
	}
	was, _ := strconv.Atoi(h[2])
	will, _ := strconv.Atoi(g[2])
	if will <= was {
		return "-"
	}
	return ""
}

// oldPostgres brings the container back that was renamed to old, or only
// stopped.
func (a *applier) oldPostgres(ctx context.Context, old string) error {
	if a.exists(ctx, old) {
		if a.exists(ctx, postgresContainer) {
			_ = a.sys.Run(ctx, nil, "docker", "stop", "--time", "60", postgresContainer)
			if err := a.sys.Run(ctx, nil, "docker", "rm", "-f", postgresContainer); err != nil {
				return fmt.Errorf("could not bring DokForge's Postgres back: %w", err)
			}
		}
		if err := a.sys.Run(ctx, nil, "docker", "rename", old, postgresContainer); err != nil {
			return fmt.Errorf("could not bring DokForge's Postgres back: %w. Its container is %s", err, old)
		}
	}
	err := a.sys.Run(ctx, nil, "docker", "start", postgresContainer)
	if err == nil {
		err = a.postgresAnswers(ctx)
	}
	if err != nil {
		return fmt.Errorf("DokForge's Postgres does not start again: %w; see docker logs %s", err, postgresContainer)
	}
	return nil
}

func (a *applier) exists(ctx context.Context, container string) bool {
	_, err := a.sys.Output(ctx, "docker", "container", "inspect", "--format", "{{.Name}}", container)
	return err == nil
}

// postgresAnswers waits until Postgres takes connections. Over TCP: while it
// gets ready it listens only on its socket.
func (a *applier) postgresAnswers(ctx context.Context) error {
	var err error
	for range 90 {
		if _, err = a.sys.Output(ctx, "docker", "exec", postgresContainer, "pg_isready", "-q", "-h", "127.0.0.1"); err == nil {
			return nil
		}
		if serr := sleep(ctx, PollInterval); serr != nil {
			return serr
		}
	}
	return fmt.Errorf("it does not answer: %w", err)
}
