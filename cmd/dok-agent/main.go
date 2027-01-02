// Command dok-agent runs on every node. It dials out to dokd (no inbound
// ports), receives the signed desired state for the node and reconciles the
// containers, edge proxy and mesh on that node to match it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/agent"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/build"
	"github.com/Disdemon/DokForge/internal/cronjob"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/guard"
	"github.com/Disdemon/DokForge/internal/links"
	"github.com/Disdemon/DokForge/internal/mesh"
	"github.com/Disdemon/DokForge/internal/move"
	"github.com/Disdemon/DokForge/internal/observe"
	"github.com/Disdemon/DokForge/internal/prune"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/registry"
	"github.com/Disdemon/DokForge/internal/scan"
	"github.com/Disdemon/DokForge/internal/sites"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/version"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const usage = `dok-agent runs on each server and keeps it in step with dokd.

Usage:
  dok-agent join --server <host:port> --token <token> [--data-dir <dir>]
  dok-agent run [--data-dir <dir>] [--interval 10s] [--dashboard-domain <domain>]
  dok-agent repoint --server <host:port> [--data-dir <dir>]   (after dokd moved; then restart dok-agent)
  dok-agent ports take|back [--data-dir <dir>]   (beside Dokploy or Coolify, when the dashboard does not answer)
  dok-agent version
  dok-agent upgrade-guard [--data-dir <dir>]   (run by systemd during an upgrade)
  dok-agent install-updates <plan>             (run by systemd to install system updates)
`

func main() {
	os.Exit(runMain(os.Args[1:], os.Stdout, os.Stderr))
}

func runMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch args[0] {
	case "join":
		err = join(ctx, args[1:], stdout)
	case "run":
		err = run(ctx, args[1:], logger)
	case "upgrade-guard":
		err = upgradeGuard(ctx, args[1:], logger)
	case "install-updates":
		err = installUpdates(ctx, args[1:])
	case "repoint":
		err = repoint(args[1:], stdout)
	case "ports":
		err = ports(ctx, args[1:], stdout, logger)
	case "hold":
		// In a container that only keeps an image from a clean-up.
		<-ctx.Done()
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "dok-agent "+version.Get().String())
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
	default:
		fmt.Fprintf(stderr, "dok-agent: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "dok-agent:", err)
		return 1
	}
	return 0
}

func join(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	server := fs.String("server", "", "dokd agent endpoint, host:port")
	token := fs.String("token", os.Getenv("DOK_JOIN_TOKEN"), "join token from `dok token create` (env DOK_JOIN_TOKEN)")
	dataDir := fs.String("data-dir", defaultDataDir(), "directory for the node identity and state cache")
	takeOver := fs.Bool("take-over", false, "on a server that joined before: go on as it is, or join anew if it was removed from DokForge, in place of what still runs from then")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *server == "" || *token == "" {
		return errors.New("join needs --server and --token")
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if *takeOver {
		id, joined, err := agent.Rejoin(ctx, *server, *token, *dataDir, nodeInfo(), earlierNodes(ctx))
		switch {
		case err != nil:
			return err
		case joined:
			fmt.Fprintf(stdout, "Joined as %s.\n", id.NodeID)
		default:
			fmt.Fprintf(stdout, "Already joined as %s; it goes on as it is.\n", id.NodeID)
		}
		return nil
	}
	id, err := agent.Join(ctx, *server, *token, *dataDir, nodeInfo())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Joined as %s. Start the agent with: dok-agent run --data-dir %s\n", id.NodeID, *dataDir)
	return nil
}

// earlierNodes are the nodes whose containers are on this server.
func earlierNodes(ctx context.Context) []string {
	d, err := docker.NewFromEnv()
	if err != nil {
		return nil
	}
	list, err := d.ListContainers(ctx, map[string]string{reconcile.LabelManaged: "true"})
	if err != nil {
		return nil
	}
	var ids []string
	for _, c := range list {
		if id := c.Labels[reconcile.LabelNode]; id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// repoint is `dok-agent repoint`: dokd was restored onto another server.
func repoint(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("repoint", flag.ContinueOnError)
	server := fs.String("server", "", "dokd's new agent endpoint, host:port")
	dataDir := fs.String("data-dir", defaultDataDir(), "directory for the node identity and state cache")
	if err := fs.Parse(args); err != nil {
		return err
	}
	old, err := agent.Repoint(*dataDir, *server)
	if err != nil {
		return err
	}
	if old == *server {
		fmt.Fprintf(stdout, "dok-agent already reaches dokd at %s. Restart it to connect again: systemctl restart dok-agent\n", *server)
		return nil
	}
	fmt.Fprintf(stdout, "dok-agent now reaches dokd at %s, not %s. Restart it: systemctl restart dok-agent\n", *server, old)
	return nil
}

func run(ctx context.Context, args []string, logger *slog.Logger) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	dataDir := fs.String("data-dir", defaultDataDir(), "directory for the node identity and state cache")
	interval := fs.Duration("interval", reconcile.DefaultInterval, "time between reconcile passes")
	tunnelImage := fs.String("tunnel-image", reconcile.DefaultTunnelImage, "image of the tunnel to Cloudflare")
	proxyImage := fs.String("proxy-image", reconcile.DefaultProxyImage, "image of the Caddy edge proxy")
	buildkitImage := fs.String("buildkit-image", build.DefaultImage, "image of the BuildKit daemon, on builders")
	dashDomain := fs.String("dashboard-domain", os.Getenv("DOK_AGENT_DASHBOARD_DOMAIN"),
		"on the control plane's own server: serve dokd's dashboard at this domain through the edge proxy (env DOK_AGENT_DASHBOARD_DOMAIN)")
	besidePlatform := fs.String("beside", os.Getenv("DOK_AGENT_BESIDE"),
		"share this server with another platform whose proxy has ports 80 and 443: dokploy or coolify (env DOK_AGENT_BESIDE)")
	dashSocket := fs.String("dashboard-socket", envOr("DOK_AGENT_DASHBOARD_SOCKET", "/var/lib/dokd/run/dokd.sock"),
		"dokd's Unix socket, from dokd --socket (env DOK_AGENT_DASHBOARD_SOCKET)")
	edgeAddress := fs.String("edge-address", os.Getenv("DOK_AGENT_EDGE_ADDRESS"),
		"this server's addresses, separated by commas, that the edge proxy takes ports 80 and 443 on; empty means all of them (env DOK_AGENT_EDGE_ADDRESS)")
	meshOn := fs.Bool("mesh", envOr("DOK_AGENT_MESH", "on") != "off",
		"join the WireGuard mesh between servers, on Linux (env DOK_AGENT_MESH=off turns it off); see docs/adr/0016-mesh.md")
	cloudMetadata := fs.Bool("cloud-metadata", os.Getenv("DOK_AGENT_CLOUD_METADATA") == "on",
		"let containers reach the cloud's metadata address, for apps that sign in to the cloud as this server (env DOK_AGENT_CLOUD_METADATA=on); see docs/adr/0111-metadata-and-registry-writes.md")
	dockerCertsDir := fs.String("docker-certs-dir", "/etc/docker/certs.d",
		"Docker's certs.d, where the agent puts what Docker needs to reach the builders' registries")
	meshEndpoint := fs.String("mesh-endpoint", os.Getenv("DOK_AGENT_MESH_ENDPOINT"),
		"host:port other servers reach this one's WireGuard port at; empty means the address dokd sees it connect from (env DOK_AGENT_MESH_ENDPOINT)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	edgeAddresses, err := reconcile.ParseAddresses(*edgeAddress)
	if err != nil {
		return fmt.Errorf("--edge-address: %w", err)
	}

	info := nodeInfo()
	var meshKey wgtypes.Key
	if *meshOn && mesh.Supported {
		key, err := mesh.LoadOrCreateKey(filepath.Join(*dataDir, "mesh.key"))
		if err != nil {
			return err
		}
		meshKey = key
		info.MeshPublicKey = key.PublicKey().String()
		info.MeshEndpoint = *meshEndpoint
	}
	a, err := agent.New(*dataDir, info, logger)
	if err != nil {
		return err
	}
	logger.Info("dok-agent starting", "node_id", a.NodeID(), "version", version.Version)

	dockerClient, err := docker.NewFromEnv()
	if err != nil {
		return err
	}
	dockerClient.LimitLogs = true
	if err := dockerClient.Ping(ctx); err != nil {
		// Keep going: workloads start once Docker answers.
		logger.Warn("docker is not reachable yet", "err", err)
	}
	// Docker 28 protects containers from other hosts by default; the mesh
	// turns that off for its own networks and keeps its own firewall.
	engine := docker.Engine{Major: 28, Firewall: "iptables"}
	if e, err := dockerClient.Engine(ctx); err == nil {
		engine = e
	}

	meshDNS := &mesh.DNS{Log: logger}
	defer meshDNS.Close()
	meshes := &mesh.Reconciler{
		Desired:  func() *agentv1.Mesh { return a.Current().GetMesh() },
		NodeID:   a.NodeID(),
		Key:      meshKey,
		Docker:   dockerClient,
		Firewall: engine.Firewall,
		DNS:      meshDNS,
		Metadata: *cloudMetadata,
		Log:      logger,
		Labels:   map[string]string{reconcile.LabelManaged: "true", reconcile.LabelNode: a.NodeID(), reconcile.LabelMesh: "true"},
	}
	if !*meshOn || !mesh.Supported {
		meshes.Desired = func() *agentv1.Mesh { return nil }
	}
	// The reconcile loop runs from the cached state whether or not dokd is
	// reachable, and straight away when a new state arrives. Workloads use
	// mesh networks only once the mesh's firewall is in place.
	desired := func() reconcile.Desired {
		d := reconcile.DesiredFrom(a.Current())
		if !meshes.Ready() {
			d = d.WithoutMesh()
		}
		return d
	}
	status := &statusMerger{send: a.SetStatus}
	// Workloads a volume backup holds stopped, which the reconciler leaves
	// alone meanwhile.
	pauses := &reconcile.Pauses{}
	protect := &guard.Apps{Docker: dockerClient, Log: logger}
	workloads := &reconcile.Workloads{
		Pauses:        pauses,
		Runtime:       dockerClient,
		NodeID:        a.NodeID(),
		Desired:       desired,
		Network:       reconcile.DefaultProxyNetwork,
		Unprotected:   engine.Major >= 28,
		OnStatus:      status.setWorkloads,
		CgroupParent:  protect.Parent,
		MemTotal:      protect.MemTotal,
		MemoryCeiling: protect.Ceiling,
		Log:           logger,
		StopTimeout:   10 * time.Second,
		PullTimeout:   15 * time.Minute,
		TrialsFile:    filepath.Join(*dataDir, "rollouts.json"),
	}
	// Websites without a container, which the proxy serves from there.
	workloads.Sites = &sites.Store{Dir: filepath.Join(*dataDir, "proxy", reconcile.SitesDir)}
	// Apps that may sleep, whose visitors reach them through the agent. If its
	// socket does not open, none sleeps.
	proxyDir := filepath.Join(*dataDir, "proxy")
	sleeper := &reconcile.Sleeper{Runtime: dockerClient, Pauses: pauses, File: filepath.Join(*dataDir, "asleep.json"),
		StopTimeout: 10 * time.Second, Log: logger}
	if ln, err := sleeper.Listen(proxyDir); err != nil {
		logger.Warn("apps cannot sleep on this server", "err", err)
		sleeper = nil
	} else {
		sleeper.Load()
		served := make(chan struct{})
		go func() {
			defer close(served)
			if err := sleeper.Serve(ctx, ln); err != nil {
				logger.Error("requests to apps that may sleep are not taken", "err", err)
			}
		}()
		// Their open requests get a moment to finish when the agent stops.
		defer func() {
			if ctx.Err() != nil {
				<-served
			}
		}()
	}
	workloads.Sleep = sleeper
	if d := dashboardRoute(*dashDomain, *dashSocket); d != nil {
		a.Dashboard = d.Domain
	}
	// The platform this server is shared with, if any.
	var neighbour *beside.Manager
	if *besidePlatform != "" {
		neighbour, err = beside.New(*besidePlatform, dockerClient, a.NodeID(), filepath.Join(*dataDir, "beside.json"), logger)
		if err != nil {
			return err
		}
	}
	edge := &reconcile.Proxy{
		Sleep:       sleeper,
		Runtime:     dockerClient,
		NodeID:      a.NodeID(),
		Desired:     desired,
		Dir:         proxyDir,
		Image:       *proxyImage,
		TunnelImage: *tunnelImage,
		Addresses:   edgeAddresses,
		Serving:     workloads.Serving,
		Site:        workloads.Site,
		Dashboard:   dashboardRoute(*dashDomain, *dashSocket),
		Beside:      neighbour,
		OnStatus:    status.setProxy,
		Log:         logger,
		PullTimeout: 15 * time.Minute,
	}
	// Old images go daily, when the disk passes 80%, and when a user asks.
	diskPath, imagesPath := "/", "/"
	if info, err := dockerClient.Info(ctx); err == nil && info.DockerRootDir != "" {
		diskPath, imagesPath = info.DockerRootDir, info.ImagesDir()
	}
	pruner := &prune.Pruner{
		Docker:   dockerClient,
		Settings: func() *agentv1.ImageSettings { return a.Current().GetImages() },
		Disk:     func() (uint64, uint64) { return observe.DiskUsage(imagesPath) },
		OnReport: status.setPrune,
		File:     filepath.Join(*dataDir, "last-prune.json"),
		Log:      logger,
	}
	pruner.Load()
	if last := pruner.Last(); last != nil {
		status.setPrune(last)
	}
	go pruner.Run(ctx)

	// Updates of the operating system: looked for daily, installed when an
	// admin asks. See docs/adr/0075-server-updates.md.
	system := newUpdater(*dataDir, logger)
	system.OnStatus = status.setSystem
	system.Load(ctx)
	go system.Loop(ctx)

	// What the workloads and the proxy write is kept on this node, so it
	// outlives their containers, and sent to the drains. Without it the
	// node still serves. See docs/adr/0051-stored-logs.md.
	logs, err := newShipper(*dataDir, dockerClient, a, workloads.NodeID, desired, logger)
	if err != nil {
		logger.Warn("logs are not stored", "err", err)
	} else {
		logs.OnStatus = status.setLogs
		workloads.BeforeRemove = logs.Finish
	}

	// What apps do for each request, where that is asked for. See
	// docs/adr/0122-following-a-request.md.
	traces, err := newRecorder(ctx, *dataDir, dockerClient, workloads, edge, logs, desired, logger)
	if err != nil {
		logger.Warn("requests are not recorded", "err", err)
	}

	// Database and volume backups run apart too: a dump or copy can take a
	// while.
	// Docker mounts restic's socket and cache from here, by a full path.
	resticDir, err := filepath.Abs(filepath.Join(*dataDir, "restic"))
	if err != nil {
		return err
	}
	backups := &backup.Runner{
		Docker:    dockerClient,
		Current:   a.Current,
		Changed:   a.Changed,
		URL:       a.BackupURL,
		Connected: a.Connected,
		Upload:    a.BackupUpload,
		Files:     a.BackupFiles,
		OnStatus:  status.setBackups,
		TempDir:   filepath.Join(*dataDir, "backups"),
		Log:       logger,
		Pauses:    pauses,

		Restic:    a.ResticJob,
		Object:    a.BackupObject,
		ResticDir: resticDir,
	}
	for _, dir := range []string{backups.TempDir, backups.ResticDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}

	// Known holes in images, looked for when dokd asks. See
	// docs/adr/0107-image-scanning.md.
	scanDir, err := filepath.Abs(filepath.Join(*dataDir, "scan"))
	if err != nil {
		return err
	}
	scanner := &scan.Scanner{Docker: dockerClient, Dir: scanDir, Ensure: workloads.EnsureImage, Log: logger,
		Disk: func() (uint64, uint64) { return observe.DiskUsage(*dataDir) }}

	oldApps := &oldApps{manager: neighbour, containers: workloads, backups: backups}
	// dokd asks for a workload's recent logs when a user or the AI
	// diagnosis needs them, and for an image cleanup when a user asks.
	clearDownloads(*dataDir)
	up := &upgrader{agent: a, dataDir: *dataDir, log: logger, exit: exitSelf}
	a.OnRequest = func(ctx context.Context, req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
		if req.GetUpgrade() != nil || req.GetFinishUpgrade() != nil {
			return up.handle(ctx, req)
		}
		if req.GetSearch() != nil || req.GetTestDrain() != nil || req.GetTrafficPages() != nil || req.GetLogCounts() != nil {
			return logRequest(ctx, logs, req)
		}
		if t := req.GetTraces(); t != nil {
			return traceRequest(ctx, traces, t)
		}
		if req.GetCheckSystem() != nil || req.GetInstallUpdates() != nil || req.GetRestartMachine() != nil {
			return systemRequest(ctx, system, req)
		}
		if sc := req.GetScanImage(); sc != nil {
			out, err := scanner.Scan(ctx, sc)
			if err != nil {
				return &agentv1.ReplyRequest{Error: err.Error()}
			}
			return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_ScanImage{ScanImage: out}}
		}
		if req.GetTakePorts() != nil || req.GetOldApp() != nil || req.GetOldPlatform() != nil {
			return oldApps.handle(ctx, req)
		}
		if req.GetPrune() != nil {
			return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_Prune{Prune: pruner.Prune(ctx, prune.TriggerRequest)}}
		}
		if d := req.GetDump(); d != nil {
			// The sending goes on after this answer, while the connection lasts.
			err := backups.Dump(ctx, d, func(ctx context.Context) (backup.DumpSender, error) { return a.SendDump(ctx) })
			if err != nil {
				return &agentv1.ReplyRequest{Error: err.Error()}
			}
			return &agentv1.ReplyRequest{}
		}
		if wr := req.GetWake(); wr != nil {
			if err := sleeper.Rouse(ctx, wr.GetWorkload()); err != nil {
				return &agentv1.ReplyRequest{Error: err.Error()}
			}
			return &agentv1.ReplyRequest{}
		}
		if sh := req.GetShell(); sh != nil {
			return a.StartShell(ctx, sh, func(ctx context.Context, sh *agentv1.StartShellRequest) (_ agent.ShellProcess, err error) {
				// It wakes for a shell, and stays awake until that ends.
				release, err := sleeper.Hold(ctx, sh.GetWorkload())
				if err != nil {
					return nil, err
				}
				defer func() {
					if err != nil {
						release()
					}
				}()
				id, err := workloads.RunningContainer(ctx, sh.GetWorkload())
				if err != nil {
					return nil, err
				}
				env := []string{}
				if sh.GetTty() {
					env = append(env, "TERM=xterm-256color")
				}
				p, err := dockerClient.StartInteractive(ctx, id, docker.InteractiveOptions{
					Cmd: sh.GetCommand(), Env: env, TTY: sh.GetTty(), Rows: uint(sh.GetRows()), Cols: uint(sh.GetCols())})
				if err != nil {
					return nil, err
				}
				return heldShell{p, release}, nil
			})
		}
		logs := req.GetLogs()
		if logs == nil {
			return &agentv1.ReplyRequest{Error: "the node does not take this request"}
		}
		out, err := workloads.Logs(ctx, logs)
		if err != nil {
			return &agentv1.ReplyRequest{Error: err.Error()}
		}
		return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_Logs{Logs: out}}
	}
	// A pass runs straight away when a new state arrives, and when a
	// pre-deploy command ends.
	wake := make(chan struct{}, 1)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.Updates():
				poke()
			}
		}
	}()
	workloads.Wake = poke
	meshes.Wake = poke
	if neighbour != nil {
		neighbour.Wake = poke
		// What it cleans up must not be DokForge's.
		keeper := &beside.Keeper{Docker: dockerClient, Needed: func() bool { return !neighbour.Gone() }, Theirs: neighbour.Halted, Log: logger}
		if self, err := os.Executable(); err == nil {
			keeper.Program = strings.TrimSuffix(self, " (deleted)") // as Linux calls it after an upgrade
		}
		neighbour.Secure = func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return keeper.Secure(ctx)
		}
		go keeper.Run(ctx)
		go neighbour.Watch(ctx)
	}
	if sleeper != nil {
		sleeper.Wake = poke
		go sleeper.Run(ctx)
	}
	workloads.Watch = &reconcile.Watch{Docker: dockerClient, NodeID: a.NodeID(), Log: logger, Wake: poke}
	go workloads.Watch.Run(ctx)
	// A rollout moves traffic to its new container before the old one
	// stops, and waits for Caddy to stop sending new requests to the old.
	workloads.OnSwitch = edge.Switch
	go edge.WatchDomains(ctx)
	// The mesh first, so workloads find it ready; then workloads, so a new
	// service's container exists before the proxy routes to it; last, the
	// networks both left go. Each runs even if an earlier one failed.
	// The registry after the mesh, whose address it listens on, and before
	// workloads, which may pull from other builders' registries.
	registries := &registry.Registry{
		Docker:    dockerClient,
		NodeID:    a.NodeID(),
		Desired:   a.Current,
		MeshReady: meshes.Ready,
		Dir:       filepath.Join(*dataDir, "registry"),
		CertsDir:  *dockerCertsDir,
		Issue:     a.RegistryCertificate,
		TLSFiles:  a.TLSFiles,
		Log:       logger,
	}
	former := &reconcile.Former{Docker: dockerClient, Nodes: agent.Former(*dataDir),
		Done: func() error { return agent.ForgetFormer(*dataDir) }, Log: logger}
	pass := reconcile.ReconcilerFunc(func(ctx context.Context) error {
		if err := former.Reconcile(ctx); err != nil {
			return err
		}
		meshErr := meshes.Reconcile(ctx)
		registryErr := registries.Reconcile(ctx)
		return errors.Join(meshErr, registryErr, workloads.Reconcile(ctx), edge.Reconcile(ctx), meshes.Cleanup(ctx))
	})
	backups.Clean()
	backups.HoldCopies()
	go reconcile.RunTriggered(ctx, *interval, wake, pass, func(err error) {
		logger.Warn("reconcile pass failed", "err", err)
	})

	// Builds run apart from the reconcile loop: they take minutes.
	builds := &build.Runner{
		Docker:      dockerClient,
		NodeID:      a.NodeID(),
		Current:     a.Current,
		Changed:     a.Changed,
		Connected:   a.Connected,
		Secrets:     a.BuildSecrets,
		Source:      a.BuildSource,
		SourceDir:   filepath.Join(*dataDir, "build-sources"),
		ConfigDir:   filepath.Join(*dataDir, "buildkit"),
		Registry:    registries.Address,
		Pushing:     registries.Pushing,
		OnStatus:    status.setBuilds,
		Log:         logger,
		Image:       *buildkitImage,
		PullTimeout: 15 * time.Minute,
	}
	go builds.Run(ctx)
	// The shipper writes out what it holds before the agent exits.
	if logs != nil {
		// Also when the control plane rejects the node, which ends run
		// with ctx still live.
		shipCtx, stopShipping := context.WithCancel(ctx)
		shipped := make(chan struct{})
		go func() {
			defer close(shipped)
			logs.Run(shipCtx)
		}()
		defer func() {
			stopShipping()
			<-shipped
		}()
	}

	// A backup that is cut off removes its files and starts what it stopped.
	backupCtx, stopBackups := context.WithCancel(ctx)
	backedUp := make(chan struct{})
	go func() {
		defer close(backedUp)
		backups.Run(backupCtx)
	}()
	defer func() {
		stopBackups()
		select {
		case <-backedUp:
		case <-time.After(15 * time.Second):
		}
	}()
	go oldApps.run(ctx)

	// Services that move to or from this server, with their files.
	crons := &cronjob.Runner{
		Docker: dockerClient,
		NodeID: workloads.NodeID,
		Config: func(ctx context.Context, ds *agentv1.DesiredState, name string, serving bool) (docker.ContainerConfig, error) {
			return workloads.JobConfig(ctx, reconcile.DesiredFrom(ds), name, serving)
		},
		Command:  workloads.CommandFor,
		Current:  a.Current,
		Changed:  a.Changed,
		OnStatus: status.setCronRuns,
		Log:      logger,

		Now:         a.Now,
		ResultsFile: filepath.Join(*dataDir, "cron-results.pb"),
	}
	moves := &move.Mover{
		Docker:    dockerClient,
		NodeID:    a.NodeID(),
		Current:   a.Current,
		Changed:   a.Changed,
		TLSFiles:  a.TLSFiles,
		MeshReady: meshes.Ready,
		Image:     workloads.EnsureImage,
		Free: func() uint64 {
			used, total := observe.DiskUsage(diskPath)
			return total - min(used, total)
		},
		Quiet: func(ds *agentv1.DesiredState, name string) bool {
			return workloads.Settled() == ds && crons.Quiet(ds, name)
		},
		Dir:      filepath.Join(*dataDir, "moves"),
		OnStatus: status.setMoves,
		Log:      logger,
	}
	go moves.Run(ctx)

	// The write-ahead log of databases with point-in-time recovery on.
	shipper := &backup.Shipper{
		Docker:  dockerClient,
		Current: a.Current,
		Ship:    a.ShipWAL,
		TempDir: backups.TempDir,
		Log:     logger,
	}
	go shipper.Run(ctx)

	// Cron runs, each in a fresh container like its service's.
	go crons.Run(ctx)

	// Resource use, averaged over each minute.
	sampler := &observe.Sampler{
		Docker: dockerClient,
		Host:   observe.Host{Disks: []string{diskPath, imagesPath}},
		Workloads: func() map[string]string {
			out := map[string]string{}
			for _, spec := range desired().Workloads {
				out[spec.Name] = workloads.Serving(spec.Name)
			}
			return out
		},
		Send: a.SendMetrics,
		Log:  logger,
	}
	if logs != nil {
		sampler.Traffic = logs.Traffic.Take
	}
	if *meshOn && mesh.Supported {
		between := &links.Mesh{Range: func() (string, string) {
			m := meshes.Desired()
			return m.GetCidr(), m.GetNodeCidr()
		}}
		sampler.Links = between.Take
	}
	go sampler.Run(ctx)

	// Uptime checks of other servers' domains, from this one.
	checks := &uptime.Runner{
		Checker:  &uptime.Checker{UserAgent: uptime.AgentPrefix + version.Version},
		Exchange: a.ExchangeUptime,
		Log:      logger,
	}
	go checks.Run(ctx)

	return a.Run(ctx)
}

// heldShell keeps the app it is in awake until it is closed.
type heldShell struct {
	agent.ShellProcess
	release func()
}

func (h heldShell) Close() error {
	defer h.release()
	return h.ShellProcess.Close()
}

// statusMerger combines the workload and proxy reconcilers' reports into
// the one status the agent sends.
type statusMerger struct {
	mu        sync.Mutex
	workloads *agentv1.ReportStatusRequest
	proxy     *agentv1.ProxyStatus
	builds    []*agentv1.BuildStatus
	backups   []*agentv1.BackupStatus
	crons     []*agentv1.CronRunStatus
	prune     *agentv1.PruneReport
	logs      *agentv1.LogsStatus
	moves     []*agentv1.MoveStatus
	system    *agentv1.SystemStatus
	send      func(*agentv1.ReportStatusRequest)
}

func (m *statusMerger) setLogs(l *agentv1.LogsStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logs = l
	// A report without the workloads' statuses would say none run.
	if m.workloads != nil {
		m.push()
	}
}

func (m *statusMerger) setSystem(s *agentv1.SystemStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.system = s
	// A report without the workloads' statuses would say none run.
	if m.workloads != nil {
		m.push()
	}
}

func (m *statusMerger) setPrune(r *agentv1.PruneReport) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prune = r
	if m.workloads != nil { // see setLogs
		m.push()
	}
}

func (m *statusMerger) setMoves(s []*agentv1.MoveStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(s) == 0 && len(m.moves) == 0 {
		return
	}
	m.moves = s
	// A report without the workloads' statuses would say none run.
	if m.workloads != nil {
		m.push()
	}
}

func (m *statusMerger) setBackups(b []*agentv1.BackupStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.backups = b
	if m.workloads != nil { // see setLogs
		m.push()
	}
}

func (m *statusMerger) setCronRuns(c []*agentv1.CronRunStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.crons = c
	if m.workloads != nil { // see setLogs
		m.push()
	}
}

func (m *statusMerger) setBuilds(b []*agentv1.BuildStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.builds = b
	if m.workloads != nil { // see setLogs
		m.push()
	}
}

func (m *statusMerger) setWorkloads(r *agentv1.ReportStatusRequest) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.workloads = r
	m.push()
}

func (m *statusMerger) setProxy(p *agentv1.ProxyStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.proxy = p
	if m.workloads != nil { // see setLogs
		m.push()
	}
}

func (m *statusMerger) push() {
	merged := &agentv1.ReportStatusRequest{}
	if m.workloads != nil {
		merged = proto.Clone(m.workloads).(*agentv1.ReportStatusRequest)
	}
	merged.Proxy = m.proxy
	merged.Builds = m.builds
	merged.Backups = m.backups
	merged.CronRuns = m.crons
	merged.LastPrune = m.prune
	merged.Logs = m.logs
	merged.Moves = m.moves
	merged.System = m.system
	m.send(merged)
}

func nodeInfo() *agentv1.NodeInfo {
	host, _ := os.Hostname()
	return &agentv1.NodeInfo{
		Hostname:     host,
		Os:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		AgentVersion: version.Version,
	}
}

func defaultDataDir() string {
	if runtime.GOOS == "linux" {
		return "/var/lib/dok-agent"
	}
	if dir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(dir, "dokforge", "agent")
	}
	return "dok-agent-data"
}

// dashboardRoute is the proxy's route to dokd, on the control plane's own
// server, or nil elsewhere.
func dashboardRoute(domain, socket string) *reconcile.DashboardRoute {
	if domain == "" {
		return nil
	}
	return &reconcile.DashboardRoute{Domain: strings.ToLower(strings.TrimSpace(domain)), Socket: socket}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
