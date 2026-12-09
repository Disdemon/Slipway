package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

// stringList is a flag that can be given more than once.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func runWorkload(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: slip run --name NAME --image IMAGE [flags] [-- command args...]

Runs a container on a server, or replaces it if NAME already runs there.

Flags:
`)
		fs.PrintDefaults()
	}
	node := fs.String("node", "", "server to run on (optional with a single server)")
	name := fs.String("name", "", "workload name: lowercase letters, digits and dashes")
	image := fs.String("image", "", "image reference, such as nginx:1.27")
	var ports, env, volumes stringList
	fs.Var(&ports, "p", "publish a port, HOST:CONTAINER[/udp] or IP:HOST:CONTAINER (repeatable)")
	fs.Var(&env, "e", "set an environment variable, KEY=VALUE (repeatable)")
	fs.Var(&volumes, "v", "mount a named volume, NAME:/path[:ro] (repeatable)")
	memory := fs.String("memory", "", "memory limit, such as 256m or 1g")
	cpus := fs.Float64("cpus", 0, "CPU limit in cores, such as 0.5")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *image == "" {
		fs.Usage()
		return errors.New("run needs --name and --image")
	}

	spec := workload.Spec{Name: *name, Image: *image, Command: fs.Args(), CPUMillis: int64(*cpus * 1000)}
	for _, p := range ports {
		port, err := parsePort(p)
		if err != nil {
			return err
		}
		spec.Ports = append(spec.Ports, port)
	}
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			return fmt.Errorf("-e %q: want KEY=VALUE", e)
		}
		if spec.Env == nil {
			spec.Env = map[string]string{}
		}
		spec.Env[k] = v
	}
	for _, v := range volumes {
		vol, err := parseVolume(v)
		if err != nil {
			return err
		}
		spec.Volumes = append(spec.Volumes, vol)
	}
	if *memory != "" {
		n, err := parseBytes(*memory)
		if err != nil {
			return err
		}
		spec.MemoryBytes = n
	}
	if err := spec.Validate(); err != nil {
		return err
	}

	nodeID, err := resolveNode(c, *node)
	if err != nil {
		return err
	}
	var resp struct {
		Generation uint64 `json:"generation"`
	}
	path := "/api/v1/nodes/" + url.PathEscape(nodeID) + "/workloads/" + url.PathEscape(spec.Name)
	if err := c.do(http.MethodPut, path, spec, &resp); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s set on %s (generation %d). Check progress with: slip ps\n", spec.Name, nodeID, resp.Generation)
	return nil
}

func listWorkloads(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ps", flag.ContinueOnError)
	fs.SetOutput(stderr)
	node := fs.String("node", "", "server to list (optional with a single server)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	nodeID, err := resolveNode(c, *node)
	if err != nil {
		return err
	}
	var resp struct {
		Generation         uint64     `json:"generation"`
		ReportedGeneration uint64     `json:"reported_generation"`
		ReportedAt         *time.Time `json:"reported_at"`
		Workloads          []struct {
			workload.Spec
			Status *struct {
				State       string `json:"state"`
				ContainerID string `json:"container_id"`
				Message     string `json:"message"`
				Current     bool   `json:"current"`
			} `json:"status"`
		} `json:"workloads"`
	}
	if err := c.do(http.MethodGet, "/api/v1/nodes/"+url.PathEscape(nodeID)+"/workloads", nil, &resp); err != nil {
		return err
	}
	if len(resp.Workloads) == 0 {
		fmt.Fprintf(stdout, "No workloads on %s. Start one with: slip run --name web --image nginx:1.27 -p 8080:80\n", nodeID)
		return nil
	}

	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tIMAGE\tPORTS\tSTATE\tCONTAINER\tMESSAGE")
	for _, w := range resp.Workloads {
		state, container, msg := "pending", "", ""
		if w.Status != nil {
			state, container, msg = w.Status.State, shortID(w.Status.ContainerID), w.Status.Message
			if !w.Status.Current && state != "failed" {
				state = "updating"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", w.Name, w.Image, formatPorts(w.Ports), state, container, msg)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if resp.ReportedGeneration < resp.Generation {
		fmt.Fprintf(stdout, "\n%s is applying changes (generation %d of %d).\n", nodeID, resp.ReportedGeneration, resp.Generation)
	}
	return nil
}

func removeWorkload(c *client, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	node := fs.String("node", "", "server to remove from (optional with a single server)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("rm needs exactly one workload name")
	}
	nodeID, err := resolveNode(c, *node)
	if err != nil {
		return err
	}
	name := fs.Arg(0)
	if err := c.do(http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(nodeID)+"/workloads/"+url.PathEscape(name), nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s removed from %s. Its volumes are kept.\n", name, nodeID)
	return nil
}

// resolveNode returns node, or the only node when node is empty.
func resolveNode(c *client, node string) (string, error) {
	if node != "" {
		return node, nil
	}
	var resp struct {
		Nodes []struct {
			ID string `json:"id"`
		} `json:"nodes"`
	}
	if err := c.do(http.MethodGet, "/api/v1/nodes", nil, &resp); err != nil {
		return "", err
	}
	switch len(resp.Nodes) {
	case 0:
		return "", errors.New("no servers have joined yet; add one with: slip token create")
	case 1:
		return resp.Nodes[0].ID, nil
	default:
		return "", fmt.Errorf("there are %d servers; choose one with --node (see slip nodes)", len(resp.Nodes))
	}
}

// parsePort parses HOST:CONTAINER[/udp] or IP:HOST:CONTAINER[/udp].
func parsePort(s string) (workload.Port, error) {
	bad := fmt.Errorf("-p %q: want HOST:CONTAINER[/udp] or IP:HOST:CONTAINER[/udp]", s)
	spec, proto, _ := strings.Cut(s, "/")
	var p workload.Port
	if proto != "" {
		p.Protocol = proto
	}
	i := strings.LastIndex(spec, ":")
	if i < 0 {
		return p, bad
	}
	hostPart, containerPart := spec[:i], spec[i+1:]
	if j := strings.LastIndex(hostPart, ":"); j >= 0 {
		p.HostIP = strings.Trim(hostPart[:j], "[]")
		hostPart = hostPart[j+1:]
	}
	var err error
	if p.HostPort, err = strconv.Atoi(hostPart); err != nil {
		return p, bad
	}
	if p.ContainerPort, err = strconv.Atoi(containerPart); err != nil {
		return p, bad
	}
	return p, nil
}

// parseVolume parses NAME:/path[:ro].
func parseVolume(s string) (workload.Volume, error) {
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 || (len(parts) == 3 && parts[2] != "ro") {
		return workload.Volume{}, fmt.Errorf("-v %q: want NAME:/path or NAME:/path:ro", s)
	}
	return workload.Volume{Name: parts[0], Path: parts[1], ReadOnly: len(parts) == 3}, nil
}

// parseBytes parses sizes such as 512m, 1g or 1048576.
func parseBytes(s string) (int64, error) {
	units := map[string]int64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30}
	mult := int64(1)
	lower := strings.TrimSuffix(strings.ToLower(s), "b")
	if lower == "" {
		return 0, fmt.Errorf("--memory %q: want a size such as 256m or 1g", s)
	}
	if u, ok := units[lower[len(lower)-1:]]; ok {
		mult = u
		lower = lower[:len(lower)-1]
	}
	n, err := strconv.ParseInt(lower, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("--memory %q: want a size such as 256m or 1g", s)
	}
	return n * mult, nil
}

func formatPorts(ports []workload.Port) string {
	var out []string
	for _, p := range ports {
		s := strconv.Itoa(p.HostPort) + "->" + strconv.Itoa(p.ContainerPort)
		if p.HostIP != "" {
			s = p.HostIP + ":" + s
		}
		if p.Protocol == "udp" {
			s += "/udp"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
