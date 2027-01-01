// Command slip is the Slipway CLI.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Disdemon/Slipway/internal/upgrade"
	"github.com/Disdemon/Slipway/internal/version"
)

const usage = `slip is the command-line client for Slipway.

Usage:
  slip [--server URL] <command>

Commands:
  login [--email E]                    Sign in and save a token for this computer
  logout                               Revoke this computer's token
  tokens                               List your API tokens
  tokens create <name> | rm <id>       Make a token for CI or an agent (--read-only, --project,
                                       --expires 30d), or revoke one
  token create [--ttl 1h] [--uses 1]   Create a token for adding a server
  nodes                                List servers and whether they are connected
  nodes remove [--keep] [--delete-data] <node-id>
                                       Remove a server; one Slipway made is destroyed at its provider
                                       unless --keep
  cloud [token|options|create|rm]      Make servers at Hetzner or DigitalOcean (slip cloud help)
  dns [check|clear|token set|token rm] DNS records for every domain through Cloudflare (slip dns help)
  address [add|main|rm] <domain>       The domains the dashboard opens at (slip address help)
  certs [add|renew|rm]                 Wildcard certificates slipd issues (slip certs help)
  nodes builder [--cpus N] [--memory SIZE] [--off] <node-id>
                                       Let a server build images from git
  nodes prune <node-id>                Delete a server's old images now
  nodes updates [--install] <node-id>  Look for updates of a server's system, and install them
                                       (--security: only security fixes; --docker: Docker too)
  nodes tunnel [--account ID] [--off] <node-id>
                                       Let visitors in through Cloudflare, with no open ports
  nodes beside [flags] <node-id>       A server shared with Dokploy or Coolify: which domains lead
                                       to Slipway, switch one (--here, --back), and ports 80 and 443
  nodes restart <node-id>              Restart a server; its apps come back with it
  projects                             List projects and their environments
  projects create <name>               Create a project
  projects rm [--services N] <name>    Remove a project, with the services it has
  environments [--project P]           List a project's environments
  environments create [--from E] <name> | rm <name>
                                       Make one, empty or a copy, or remove one
  run --name N --image I [flags] [-- command...]
  run --name N --git URL [flags] [-- command...]
                                       Create or update a service (see slip run -h)
  ps [--project P] [--watch]           List services, where they run and their status
  env [--project P] <name>             Show a service's variables and secrets, or,
                                       with shared as the name, the environment's
  env set [--secret] [--build|--build-only] <name> KEY=VALUE...
  env unset <name> KEY...              Change them, as a new deploy
  env scope <name> runtime|build|build-only KEY...
                                       Choose which of them builds get
  secret-store [connect|sync|disconnect] [flags]
                                       Have an environment's shared secrets come
                                       from Infisical (see slip secret-store -h)
  changes [--project P]                Show the changes made in the dashboard that
                                       wait for review, and what they would do
  changes deploy|discard               Deploy them all together, or drop them
  changes compare|copy --from E        Show what environment E has that another does
                                       not, and copy some of it there
  redeploy [--project P] <name>        Deploy a service again with fresh containers
  scale [--project P] <name> <n>       Run n replicas of a service across servers (1-20)
  scale --min N --max N [--cpu N]      Run as many replicas as a service needs (--off stops that)
        [--requests N] <name>
  duplicate [--project P] <name> <new> Make a new service with the settings of another
  move [--project P] <name> <server>   Move a service to another server with its files
  move --cancel|--clean-up <name>      Stop a move, or delete the copy an old one left
  failover on|off <name>               Keep a second copy of a Postgres database on
                                       another server, which takes over if one is lost
  failover status|switch|replace <name>
                                       Show how it does, change places, or give a lost
                                       server's part to another one
  service maintenance on|off <name>    Show visitors a maintenance page (slip service help)
  service sleep --after T <name>       Stop a service while nobody visits it, or never
  service wake <name>                  Wake a sleeping service now
  rm [--project P] <name>              Stop and remove a service
  deploys [--project P] [--output N] <name>
                                       Show a service's deploy history
  pre-deploy [--project P] <name> [cmd]
                                       Run a command, such as a migration, before each deploy
  rollback [--project P] [--to N] <name>
                                       Return a service to an earlier deploy
  deploy [--project P] [--commit SHA] <name>
                                       Build a service from git and deploy it
  builds [--project P] [--log N] <name>
                                       Show a service's builds, or one build's log
  builds cancel <name> [number]        End a build that waits or runs
  builds limit <name> [90m]            Show or set how long a service's builds may take
  logs [--project P] [-f] <name>       Show a service's output and follow it
  logs [--since 2h] [--grep T] [--field k=v] [--http|--all] <name>
                                       Search its stored logs and HTTP requests
  traces [--slowest] [--failed] [--since 1h] [<id>]
                                       Follow requests through the apps, and see what
                                       one waited for (slip traces help)
  log-settings [--retention-days N] [--max-mb N] [--http-logs on|off]
                                       How long servers keep logs, and what they hold
  drains [add|test|rm]                 Send logs to other tools (slip drains add --help)
  shell [--console] <name> [-- cmd...] A shell in a service's container, a database's console,
                                       or one command
  cron [--project P] <name>            List a service's cron jobs
  cron add|set|rm|run|runs|logs ...    Run commands on a schedule (slip cron help)
  metrics [--range 1h] <name>          A service's CPU, memory and network (--node ID for a server)
  alerts                               Firing and recent alerts; rules and channels (slip alerts help)
  audit                                Who changed what, from where; check and export it (slip audit help)
  uptime [show|add|set|rm]             Uptime checks of your domains and other addresses (slip uptime help)
  probes [create|rm]                   Machines that run uptime checks from outside (slip probes help)
  probe                                Run as a probe, with $SLIP_PROBE_TOKEN
  status-pages                         List the public status pages
  incidents [open|update]              Incidents on status pages (slip incidents help)
  members [add|set|password|rm] ...    Your team: roles, projects and two-factor (slip members help)
  sso [set|rm|require] ...             Single sign-on with Google, GitHub or OpenID Connect (slip sso help)
  upgrade [latest|VERSION|servers]     Upgrade Slipway, with a rollback if it goes wrong (slip upgrade help)
  diagnose [--project P] <name>        Ask the AI why a deploy or build failed
  ai [set|rm]                          Show or set the AI provider and its key
  ai plans|show|approve|deny|undo      Review and approve the fixes the AI proposes
  ai policies [add|rm]                 Say what the AI may do without approval
  mcp                                  Serve MCP on stdio for an AI agent (claude mcp add slipway -- slip mcp)
  webhook [--project P] <name>         Show how to build on every git push
  deploy-link [--project P] <name>     Show the link that deploys a service when called
  watch-paths <name> [GLOB...]         Show or set the paths a push must change to build a service
  wait-for-ci <name> [on|off]          Deploy a pushed commit only once its CI passed
  github [repos]                       Show the GitHub App, or the repositories it reaches
  git [connect|repos|disconnect]       Connect GitLab, Gitea, Forgejo or Bitbucket
  registry [login|logout]              Sign in to registries, to pull private images
  db create [--engine E] <name>        Make a Postgres, MySQL, MariaDB, MongoDB or Redis database
  db public [on|off] <name>            Show, open or close a database's public port
  db password --yes <name>             Give a database new passwords
  db login add|rm|ls <name>            Logins that can look at the data and change nothing
  db upgrade [--to V] [--move] <name>  Practise or make the move to a newer version
  db pool on|off|status <name>         Share a few connections among many (PostgreSQL)
  backups [--project P] <name>         List a database's or a service's volume backups
  backups now|restore|download|schedule|storage ...
                                       Back up, restore, schedule volume backups, and set where backups go
  drills [now|schedule] [--project P] <name>
                                       Check a database's backups restore, now or on a schedule
  pitr [on|off|restore|switch] [--project P] <name>
                                       Restore a Postgres database to any minute of the last days
  scan [accept] [--project P] <name>   List the known holes in a service's image, or accept some
  timeline [--project P] [--service S] [--since 24h]
                                       What changed and what broke in a project, newest first
  templates [ls|show]                  List the app templates, or show one (community ones as catalogue/name)
  templates catalogues [ls|add|on|off|rm|refresh]
                                       Manage where community templates come from
  templates save --title T             Make a template of your own from a project
  templates deploy --domain D <name>   Deploy an app such as Plausible or Gitea, with its databases
  up [-f slipway.toml] [--prune]       Apply a slipway.toml, uploading the folders it builds,
                                       and wait until it is up
  validate [-f slipway.toml]           Check a slipway.toml without applying it
  export [--project P] [-o FILE]       Write an environment as a slipway.toml
  eject [--project P] [--with-secrets] Write docker-compose.yml, a Caddyfile and backup
                                       scripts that run it without Slipway
  compose up -f FILE | --git URL       Deploy a Compose file as a stack of services
  compose [ls|show|apply|rm] ...       List, show, apply again or forget stacks (slip compose help)
  previews [--project P]               List preview environments of pull requests
  previews enable|env|rm|disable ...   Turn them on and set them up (see slip previews help)
  version                              Print the CLI version
  help                                 Show this help

The server defaults to $SLIP_SERVER, the one slip login last signed in to,
or http://127.0.0.1:7070. $SLIP_TOKEN overrides the saved token.
Commands on a service work in the "default" project and its production
environment unless given --project and --environment. Slipway picks a server
for each service; run --node <node-id> pins it to one.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	global := flag.NewFlagSet("slip", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.Usage = func() { fmt.Fprint(stderr, usage) }
	cfg := loadConfig()
	defaultServer := envOr("SLIP_SERVER", cfg.Server)
	if defaultServer == "" {
		defaultServer = "http://127.0.0.1:7070"
	}
	server := global.String("server", defaultServer, "slipd API URL")
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	args = global.Args()
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	base, err := serverURL(*server)
	if err != nil {
		fmt.Fprintln(stderr, "slip:", err)
		return 2
	}
	c := &client{base: base, http: &http.Client{Timeout: 30 * time.Second}}
	c.token = os.Getenv("SLIP_TOKEN")
	if saved, err := serverURL(cfg.Server); c.token == "" && err == nil && saved == c.base {
		c.token = cfg.Token
	}
	if (c.token != "" || args[0] == "login") && readableOnTheWay(c.base) {
		fmt.Fprintf(stderr, "Warning: %s is not encrypted, so others on the way can read your password and token. Use its https:// address.\n", c.base)
	}
	switch {
	case args[0] == "version" || args[0] == "--version" || args[0] == "-v":
		fmt.Fprintln(stdout, "slip "+version.Get().String())
		return 0
	case args[0] == "help" || args[0] == "--help" || args[0] == "-h":
		fmt.Fprint(stdout, usage)
		return 0
	case args[0] == "login":
		err = login(c, args[1:], stdout, stderr)
	case args[0] == "logout" && len(args) == 1:
		err = logout(c, stdout)
	case args[0] == "tokens":
		err = tokensCommand(c, args[1:], stdout)
	case args[0] == "env":
		err = envCommand(c, args[1:], stdout, stderr)
	case args[0] == "redeploy":
		err = redeployService(c, args[1:], stdout, stderr)
	case args[0] == "deploy-link":
		err = deployLink(c, args[1:], stdout, stderr)
	case args[0] == "watch-paths":
		err = watchPaths(c, args[1:], stdout, stderr)
	case args[0] == "wait-for-ci":
		err = waitForCI(c, args[1:], stdout, stderr)
	case args[0] == "secret-store":
		err = secretStore(c, args[1:], stdout, stderr)
	case args[0] == "scan":
		err = scanCommand(c, args[1:], stdout, stderr)
	case args[0] == "pre-deploy":
		err = preDeployCommand(c, args[1:], stdout, stderr)
	case args[0] == "service":
		err = serviceCommand(c, args[1:], stdout, stderr)
	case args[0] == "changes":
		err = changesCommand(c, args[1:], stdout, stderr)
	case args[0] == "duplicate":
		err = duplicateService(c, args[1:], stdout, stderr)
	case args[0] == "move":
		err = moveService(c, args[1:], stdout, stderr)
	case args[0] == "failover":
		err = failoverCommand(c, args[1:], stdout, stderr)
	case args[0] == "scale":
		err = scaleService(c, args[1:], stdout, stderr)
	case args[0] == "token" && len(args) > 1 && args[1] == "create":
		err = tokenCreate(c, args[2:], stdout, stderr)
	case args[0] == "nodes" && len(args) == 1:
		err = nodesList(c, stdout)
	case args[0] == "nodes" && len(args) > 2 && args[1] == "remove":
		err = nodesRemove(c, args[2:], stdout, stderr)
	case args[0] == "cloud":
		err = cloudCommand(c, args[1:], stdout, stderr)
	case args[0] == "dns":
		err = dnsCommand(c, args[1:], stdout, stderr)
	case args[0] == "address":
		err = addressCommand(c, args[1:], stdout, stderr)
	case args[0] == "sso":
		err = ssoCommand(c, args[1:], stdout, stderr)
	case args[0] == "certs":
		err = certsCommand(c, args[1:], stdout)
	case args[0] == "nodes" && len(args) == 3 && args[1] == "prune":
		err = nodesPrune(c, args[2], stdout)
	case args[0] == "nodes" && len(args) > 2 && args[1] == "updates":
		err = nodesUpdates(c, args[2:], stdout, stderr)
	case args[0] == "nodes" && len(args) > 2 && args[1] == "tunnel":
		err = nodesTunnel(c, args[2:], stdout, stderr)
	case args[0] == "nodes" && len(args) > 2 && args[1] == "beside":
		err = nodesBeside(c, args[2:], stdout, stderr)
	case args[0] == "nodes" && len(args) == 3 && args[1] == "restart":
		err = nodesRestart(c, args[2], stdout)
	case args[0] == "nodes" && len(args) > 1 && args[1] == "builder":
		err = nodesBuilder(c, args[2:], stdout, stderr)
	case args[0] == "deploy":
		err = deployService(c, args[1:], stdout, stderr)
	case args[0] == "builds":
		err = listBuilds(c, args[1:], stdout, stderr)
	case args[0] == "webhook":
		err = showWebhook(c, args[1:], stdout, stderr)
	case args[0] == "github":
		err = githubCommand(c, args[1:], stdout)
	case args[0] == "git":
		err = gitCommand(c, args[1:], stdout, stderr)
	case args[0] == "registry":
		err = registryCommand(c, args[1:], stdout, stderr)
	case args[0] == "logs":
		err = logsCommand(c, args[1:], stdout, stderr)
	case args[0] == "traces":
		err = tracesCommand(c, args[1:], stdout, stderr)
	case args[0] == "log-settings":
		err = logSettingsCommand(c, args[1:], stdout, stderr)
	case args[0] == "drains":
		err = drainsCommand(c, args[1:], stdout, stderr)
	case args[0] == "diagnose":
		err = diagnoseCommand(c, args[1:], stdout, stderr)
	case args[0] == "metrics":
		err = metricsCommand(c, args[1:], stdout, stderr)
	case args[0] == "alerts":
		err = alertsCommand(c, args[1:], stdout, stderr)
	case args[0] == "audit":
		err = auditCommand(c, args[1:], stdout, stderr)
	case args[0] == "shell":
		err = shellCommand(c, args[1:], stdout, stderr)
	case args[0] == "cron":
		err = cronCommand(c, args[1:], stdout, stderr)
	case args[0] == "members":
		err = membersCommand(c, args[1:], stdout, stderr)
	case args[0] == "upgrade":
		err = upgradeCommand(c, args[1:], stdout, stderr)
	case args[0] == "ai":
		err = aiCommand(c, args[1:], stdout, stderr)
	case args[0] == "mcp":
		err = mcpCommand(c, args[1:], os.Stdin, stdout, stderr)
	case args[0] == "uptime":
		err = uptimeCommand(c, args[1:], stdout, stderr)
	case args[0] == "probes":
		err = probesCommand(c, args[1:], stdout)
	case args[0] == "probe":
		c.http.Timeout = 0
		err = probeRun(c, args[1:], stdout, stderr)
	case args[0] == "status-pages":
		err = statusPagesCommand(c, args[1:], stdout)
	case args[0] == "incidents":
		err = incidentsCommand(c, args[1:], stdout, stderr)
	case args[0] == "db":
		err = dbCommand(c, args[1:], stdout, stderr)
	case args[0] == "backups":
		err = backupsCommand(c, args[1:], stdout, stderr)
	case args[0] == "drills":
		err = drillsCommand(c, args[1:], stdout, stderr)
	case args[0] == "pitr":
		err = pitrCommand(c, args[1:], stdout, stderr)
	case args[0] == "timeline":
		err = timelineCommand(c, args[1:], stdout, stderr)
	case args[0] == "run":
		err = runService(c, args[1:], stdout, stderr)
	case args[0] == "ps":
		err = listServices(c, args[1:], stdout, stderr)
	case args[0] == "rm":
		err = removeService(c, args[1:], stdout, stderr)
	case args[0] == "deploys":
		err = listDeploys(c, args[1:], stdout, stderr)
	case args[0] == "rollback":
		err = rollbackService(c, args[1:], stdout, stderr)
	case args[0] == "projects":
		err = projectsCommand(c, args[1:], stdout, stderr)
	case args[0] == "previews":
		err = previewsCommand(c, args[1:], stdout, stderr)
	case args[0] == "compose":
		err = composeCommand(c, args[1:], stdout, stderr)
	case args[0] == "templates":
		err = templatesCommand(c, args[1:], stdout, stderr)
	case args[0] == "up":
		err = upCommand(c, args[1:], stdout, stderr)
	case args[0] == "validate":
		err = validateCommand(args[1:], stdout, stderr)
	case args[0] == "export":
		err = exportCommand(c, args[1:], stdout, stderr)
	case args[0] == "eject":
		err = ejectCommand(c, args[1:], stdout, stderr)
	case args[0] == "environments" || args[0] == "envs":
		err = environmentsCommand(c, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "slip: unknown command %q\n\n%s", strings.Join(args, " "), usage)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	var exit exitStatus
	if errors.As(err, &exit) {
		return int(exit)
	}
	if err != nil {
		fmt.Fprintln(stderr, "slip:", err)
		return 1
	}
	return 0
}

func tokenCreate(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("token create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	ttl := fs.Duration("ttl", time.Hour, "how long the token stays valid")
	uses := fs.Int("uses", 1, "how many servers can join with it")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var tok struct {
		Token          string    `json:"token"`
		ExpiresAt      time.Time `json:"expires_at"`
		Uses           int       `json:"uses"`
		JoinCommand    string    `json:"join_command"`
		InstallCommand string    `json:"install_command"`
	}
	body := map[string]any{"ttl": ttl.String(), "uses": *uses}
	if err := c.do(http.MethodPost, "/api/v1/join-tokens", body, &tok); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Join token (valid until %s, %d use(s)):\n\n  %s\n\n", tok.ExpiresAt.Local().Format(time.RFC1123), tok.Uses, tok.Token)
	if tok.InstallCommand != "" {
		fmt.Fprintf(stdout, "On a fresh Ubuntu or Debian server, run:\n\n  %s\n\nWhere slip-agent is already installed:\n\n  %s\n", tok.InstallCommand, tok.JoinCommand)
		return nil
	}
	fmt.Fprintf(stdout, "On the new server, run:\n\n  %s\n", tok.JoinCommand)
	return nil
}

func nodesList(c *client, stdout io.Writer) error {
	var resp struct {
		Nodes []struct {
			ID           string     `json:"id"`
			Hostname     string     `json:"hostname"`
			OS           string     `json:"os"`
			Arch         string     `json:"arch"`
			AgentVersion string     `json:"agent_version"`
			Generation   uint64     `json:"generation"`
			Connected    bool       `json:"connected"`
			LastSeen     *time.Time `json:"last_seen"`
			Proxy        *struct {
				State   string `json:"state"`
				Message string `json:"message"`
			} `json:"proxy"`
			Builder *struct {
				CPUMillis   int64 `json:"cpu_millis"`
				MemoryBytes int64 `json:"memory_bytes"`
			} `json:"builder"`
			Capacity *struct {
				Warning string `json:"warning"`
			} `json:"capacity"`
		} `json:"nodes"`
	}
	if err := c.do(http.MethodGet, "/api/v1/nodes", nil, &resp); err != nil {
		return err
	}
	if len(resp.Nodes) == 0 {
		fmt.Fprintln(stdout, "No servers yet. Add one with: slip token create")
		return nil
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tHOSTNAME\tPLATFORM\tAGENT\tSTATUS\tGENERATION\tPROXY\tBUILDER")
	var proxyErrors, warnings []string
	for _, n := range resp.Nodes {
		status := "disconnected"
		if n.Connected {
			status = "connected"
		} else if n.LastSeen != nil {
			status = "last seen " + n.LastSeen.Local().Format(time.DateTime)
		}
		proxy := "-"
		if n.Proxy != nil {
			proxy = n.Proxy.State
			if n.Proxy.Message != "" {
				proxyErrors = append(proxyErrors, n.ID+": "+n.Proxy.Message)
			}
		}
		if n.Capacity != nil && n.Capacity.Warning != "" {
			warnings = append(warnings, n.Hostname+": "+n.Capacity.Warning)
		}
		builder := "-"
		if n.Builder != nil {
			builder = builderLimits(n.Builder.CPUMillis, n.Builder.MemoryBytes)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s/%s\t%s\t%s\t%d\t%s\t%s\n", n.ID, n.Hostname, n.OS, n.Arch, n.AgentVersion, status, n.Generation, proxy, builder)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(proxyErrors) > 0 {
		fmt.Fprintln(stdout, "\nEdge proxy errors:")
		for _, e := range proxyErrors {
			fmt.Fprintln(stdout, "  "+e)
		}
	}
	if len(warnings) > 0 {
		fmt.Fprintln(stdout, "\nToo full:")
		for _, w := range warnings {
			fmt.Fprintln(stdout, "  "+w)
		}
	}
	return nil
}

func nodesRemove(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("nodes remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	keep := fs.Bool("keep", false, "leave a server Slipway made running at its provider")
	lose := fs.Bool("delete-data", false, "do without the files of the services on it, which do not move by themselves: databases too")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("nodes remove needs exactly one server")
	}
	id := fs.Arg(0)
	path := "/api/v1/nodes/" + url.PathEscape(id)
	var would struct {
		Destroys bool `json:"destroys"`
		Files    []struct {
			Label      string     `json:"label"`
			OldCopy    bool       `json:"old_copy"`
			BackedUpAt *time.Time `json:"backed_up_at"`
		} `json:"files"`
	}
	if err := c.do(http.MethodGet, path+"/removal", nil, &would); err != nil {
		return err
	}
	var names []string
	if len(would.Files) > 0 {
		fmt.Fprintln(stdout, "Only on this server are the files of:")
	}
	for _, f := range would.Files {
		names = append(names, f.Label)
		backed := "no backup"
		if f.BackedUpAt != nil {
			backed = "last backup " + f.BackedUpAt.Local().Format("2006-01-02 15:04")
		}
		if f.OldCopy {
			backed = "what it wrote here before it moved; " + backed
		}
		fmt.Fprintf(stdout, "  %s (%s)\n", f.Label, backed)
	}
	query := url.Values{}
	if *keep {
		query.Set("keep", "true")
	}
	if len(names) > 0 {
		if !*lose {
			return errors.New("nothing was removed: those files do not move by themselves. Move the services with slip move, or delete them; if you can do without the files, such as when the server is lost, add --delete-data. A backup can be restored into a new database afterwards")
		}
		query.Set("losing", strings.Join(names, ","))
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Removed %s.", id)
	switch {
	case would.Destroys && *keep:
		fmt.Fprint(stdout, " It keeps running at its provider.")
	case would.Destroys:
		fmt.Fprint(stdout, " It is destroyed at its provider once its other services run elsewhere.")
	case len(names) > 0:
		fmt.Fprint(stdout, " Those files stay on its disk, if that still works.")
	}
	fmt.Fprintln(stdout)
	return nil
}

// nodesPrune asks a server to delete its old images now. Servers also do
// it daily, and when their disk passes 80%. See
// docs/adr/0025-image-cleanup.md.
func nodesPrune(c *client, id string, stdout io.Writer) error {
	var resp struct {
		ImagesRemoved int    `json:"images_removed"`
		BytesFreed    int64  `json:"bytes_freed"`
		Error         string `json:"error"`
	}
	// A cleanup of many images takes a while; slipd waits up to 10 minutes.
	long := *c
	long.http = &http.Client{Timeout: 11 * time.Minute, Transport: c.http.Transport}
	if err := long.do(http.MethodPost, "/api/v1/nodes/"+url.PathEscape(id)+"/prune", nil, &resp); err != nil {
		return err
	}
	switch resp.ImagesRemoved {
	case 0:
		fmt.Fprintf(stdout, "%s had no old images to delete.\n", id)
	case 1:
		fmt.Fprintf(stdout, "Deleted 1 old image on %s, freeing %s.\n", id, humanBytes(resp.BytesFreed))
	default:
		fmt.Fprintf(stdout, "Deleted %d old images on %s, freeing %s.\n", resp.ImagesRemoved, id, humanBytes(resp.BytesFreed))
	}
	if resp.Error != "" {
		fmt.Fprintf(stdout, "Some could not be deleted: %s\n", resp.Error)
	}
	return nil
}

type client struct {
	base  string
	http  *http.Client
	token string
	// anon marks requests that sign in rather than carry a token.
	anon bool
}

// do sends a JSON request and decodes a JSON response into out (if
// non-nil), or copies it there if out is an io.Writer.
func (c *client) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return passingError{fmt.Errorf("cannot reach slipd at %s: %w", c.base, err)}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return c.apiError(resp)
	}
	if out == nil {
		return nil
	}
	if w, ok := out.(io.Writer); ok {
		_, err := io.Copy(w, resp.Body)
		return err
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return passingError{fmt.Errorf("slipd's answer cannot be read: %w", err)}
	}
	return nil
}

// passingError is a failure that may be over in a moment: slipd restarts, or
// the network is gone.
type passingError struct{ error }

func (e passingError) Unwrap() error { return e.error }

// poll asks for something that is under way. A failure that may pass is
// tried again until the deadline.
func (c *client) poll(path string, out any, deadline time.Time, stdout io.Writer) error {
	for said := false; ; said = true {
		err := c.do(http.MethodGet, path, nil, out)
		if passing := (passingError{}); !errors.As(err, &passing) || time.Now().After(deadline) {
			return err
		}
		if !said {
			fmt.Fprintf(stdout, "Lost touch with slipd; trying again: %v\n", err)
		}
		time.Sleep(5 * pollInterval)
	}
}

// serverURL is a server's address as requests use it. One without a scheme
// is taken to speak HTTPS, unless it is on this computer.
func serverURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	bare := !strings.Contains(s, "://")
	if s = strings.TrimRight(s, "/"); s == "" {
		return "", nil
	}
	if bare {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("%q is not a server's address; give one such as https://slipway.example.com", s)
	}
	if ip := net.ParseIP(u.Hostname()); bare && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()) {
		u.Scheme = "http"
	}
	return u.String(), nil
}

// tailnet is the range of addresses that Tailscale and carriers use inside
// their networks.
var tailnet = netip.MustParsePrefix("100.64.0.0/10")

// readableOnTheWay reports whether a server is asked without encryption over
// more than a private network.
func readableOnTheWay(server string) bool {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !tailnet.Contains(ip)
	}
	// Names without a dot, and those endings, are only known in a network.
	for _, end := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(host, end) {
			return false
		}
	}
	return strings.Contains(host, ".")
}

// doAnon sends a request without the token. With any401 it decodes the
// body of a 401 response too.
func (c *client) doAnon(method, path string, in, out any, any401 bool) error {
	anon := *c
	anon.token, anon.anon = "", true
	if !any401 {
		return anon.do(method, path, in, out)
	}
	req, err := http.NewRequest(method, c.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach slipd at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusUnauthorized {
		return c.apiError(resp)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// errCodeRequired is a sign-in with the right password for an account with
// two-factor sign-in on, but no code.
var errCodeRequired = errors.New("this account has two-factor sign-in on: give the code from your authenticator app with --code")

// errNoPassword is for an account slip cannot sign in to with a password
// and a code.
func errNoPassword(why string) error {
	return fmt.Errorf("%s. Make an API token in the dashboard, under Settings, then run: slip login --token-stdin", why)
}

// apiError turns an error response into an error.
func (c *client) apiError(resp *http.Response) error {
	err := c.answerError(resp)
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return passingError{err}
	}
	return err
}

const versionPath = "/api/v1/version"

// tooOld explains a request slipd does not understand when it is older than
// slip.
func (c *client) tooOld(why string) string {
	if !strings.Contains(why, "json: unknown field") && why != "no such API route" {
		return ""
	}
	var server version.Info
	mine := version.Get().Version
	if c.do(http.MethodGet, versionPath, nil, &server) != nil || !upgrade.Newer(mine, server.Version) {
		return ""
	}
	return fmt.Sprintf("\nThis slip is %s and the server runs %s, which does not know this yet. Upgrade the server with: slip upgrade latest", mine, server.Version)
}

func (c *client) answerError(resp *http.Response) error {
	if resp.StatusCode == http.StatusUnauthorized && !c.anon {
		if c.token == "" {
			return fmt.Errorf("not signed in to %s; run: slip login", c.base)
		}
		return fmt.Errorf("the token for %s is not valid any more; run: slip login", c.base)
	}
	var apiErr struct {
		Error           string `json:"error"`
		TOTPRequired    bool   `json:"totp_required"`
		PasskeyRequired bool   `json:"passkey_required"`
		SSORequired     bool   `json:"sso_required"`
	}
	if json.NewDecoder(resp.Body).Decode(&apiErr) == nil && apiErr.Error != "" {
		switch {
		case apiErr.TOTPRequired:
			return errCodeRequired
		case apiErr.PasskeyRequired:
			return errNoPassword("This account confirms sign-ins with a passkey, which slip cannot use")
		case apiErr.SSORequired:
			return errNoPassword("This team signs in with single sign-on or a passkey, not a password")
		}
		if resp.Request.URL.Path == versionPath {
			return errors.New(apiErr.Error)
		}
		return errors.New(apiErr.Error + c.tooOld(apiErr.Error))
	}
	return fmt.Errorf("slipd returned %s", resp.Status)
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}
