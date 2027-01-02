// Package docker is a minimal client for the Docker Engine API, covering the
// calls dok-agent needs. See docs/adr/0003-running-workloads-with-docker.md.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// APIVersion is the Docker Engine API version used (Docker 25 and later).
const APIVersion = "1.44"

// ErrNotFound is returned when Docker reports that an object does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when Docker refuses a request because something
// with the same name already exists.
var ErrConflict = errors.New("conflict")

// Client talks to one Docker daemon.
type Client struct {
	http *http.Client
	base string // scheme://host/v1.44
	// dial opens a connection to the daemon, for requests that take it
	// over, such as an interactive exec.
	dial func(ctx context.Context) (net.Conn, error)

	// LimitLogs bounds the log file Docker keeps of each container this
	// client makes, which has no limit by default. A container's own
	// LogConfig comes first.
	LimitLogs bool
	logMu     sync.Mutex
	// logDriver is the daemon's log driver, once known.
	logDriver string
}

// How much of a container's output Docker keeps: LogFiles files of LogSize.
const (
	LogSize  = "10m"
	LogFiles = "3"
)

// NewFromEnv connects as the docker CLI would: DOCKER_HOST if set, otherwise
// the default Unix socket. TLS connections are not supported yet.
func NewFromEnv() (*Client, error) {
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	return New(host)
}

// New connects to host, a unix:// socket path or a tcp:// address.
func New(host string) (*Client, error) {
	u, err := url.Parse(host)
	if err != nil {
		return nil, fmt.Errorf("docker host %q: %w", host, err)
	}
	transport := &http.Transport{
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	var base string
	var dial func(ctx context.Context) (net.Conn, error)
	switch u.Scheme {
	case "unix":
		socket := u.Path
		dial = func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "unix", socket) }
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }
		base = "http://docker"
	case "tcp", "http":
		addr := u.Host
		dial = func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", addr) }
		base = "http://" + u.Host
	default:
		return nil, fmt.Errorf("docker host %q: only unix:// and tcp:// are supported", host)
	}
	return &Client{http: &http.Client{Transport: transport}, base: base + "/v" + APIVersion, dial: dial}, nil
}

// Container is a container as listed by Docker.
type Container struct {
	ID    string   `json:"Id"`
	Names []string `json:"Names"`
	Image string   `json:"Image"`
	// ImageID is the ID of the image the container was made from.
	ImageID string `json:"ImageID"`
	State   string `json:"State"` // created, running, restarting, exited, paused, dead
	// Created is when the container was made, in Unix seconds.
	Created int64             `json:"Created"`
	Status  string            `json:"Status"`
	Labels  map[string]string `json:"Labels"`
	// NetworkSettings lists the networks the container is attached to.
	NetworkSettings struct {
		Networks map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
	HostConfig struct {
		// NetworkMode is "container:" and an ID for one that has no network of
		// its own.
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	// Mounts are the volumes and folders the container has.
	Mounts []Mounted `json:"Mounts"`
}

// Joins reports whether the container is in the network of another one, which
// must run first.
func (c Container) Joins() bool { return strings.HasPrefix(c.HostConfig.NetworkMode, joins) }

// joins is before the other container in a network mode.
const joins = "container:"

// Mounted is a volume or a folder a container has.
type Mounted struct {
	Type string `json:"Type"`
	Name string `json:"Name"`
	// Source is where it is on the server, and Destination in the container.
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
}

// Uses reports whether the container mounts one of the named volumes.
func (c Container) Uses(volumes ...string) bool {
	for _, m := range c.Mounts {
		if m.Type == "volume" && slices.Contains(volumes, m.Name) {
			return true
		}
	}
	return false
}

// OnNetwork reports whether the container is attached to the named network.
func (c Container) OnNetwork(name string) bool {
	_, ok := c.NetworkSettings.Networks[name]
	return ok
}

// Running reports whether the container is up (or being restarted by Docker).
func (c Container) Running() bool { return c.State == "running" || c.State == "restarting" }

// Name returns the container's name without the leading slash.
func (c Container) Name() string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// Ping checks that the daemon answers.
func (c *Client) Ping(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/_ping", nil, nil, nil)
}

// ListContainers lists all containers, running or not, that have every one
// of the given labels (key=value).
func (c *Client) ListContainers(ctx context.Context, labels map[string]string) ([]Container, error) {
	filter := map[string][]string{"label": {}}
	for k, v := range labels {
		filter["label"] = append(filter["label"], k+"="+v)
	}
	raw, err := json.Marshal(filter)
	if err != nil {
		return nil, err
	}
	q := url.Values{"all": {"1"}, "filters": {string(raw)}}
	var out []Container
	if err := c.do(ctx, http.MethodGet, "/containers/json", q, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ImageExists reports whether an image is present on the node.
func (c *Client) ImageExists(ctx context.Context, ref string) (bool, error) {
	err := c.do(ctx, http.MethodGet, "/images/"+escapeRef(ref)+"/json", nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// PullImage pulls ref, which must carry a tag or digest (see
// workload.NormalizeImage); without one Docker pulls every tag.
func (c *Client) PullImage(ctx context.Context, ref string) error {
	return c.PullImageAs(ctx, ref, "")
}

// PullImageAs pulls ref signed in to its registry. auth is the
// X-Registry-Auth header, or "" to pull as anyone.
func (c *Client) PullImageAs(ctx context.Context, ref, auth string) error {
	req, err := c.newRequest(ctx, http.MethodPost, "/images/create", url.Values{"fromImage": {ref}}, nil)
	if err != nil {
		return err
	}
	if auth != "" {
		req.Header.Set("X-Registry-Auth", auth)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	// The pull runs while the progress stream is read.
	return progressError(resp.Body, "pull "+ref)
}

// ContainerConfig is the body of a create request. Only the fields DokForge
// sets are listed.
type ContainerConfig struct {
	Image        string              `json:"Image"`
	Cmd          []string            `json:"Cmd,omitempty"`
	Entrypoint   []string            `json:"Entrypoint,omitempty"`
	User         string              `json:"User,omitempty"`
	WorkingDir   string              `json:"WorkingDir,omitempty"`
	Hostname     string              `json:"Hostname,omitempty"`
	Env          []string            `json:"Env,omitempty"`
	Labels       map[string]string   `json:"Labels,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	HostConfig   HostConfig          `json:"HostConfig"`
	// Files are written into the container once Docker has made it.
	Files []File `json:"-"`
	// NetworkingConfig attaches the container to networks at creation.
	NetworkingConfig *NetworkingConfig `json:"NetworkingConfig,omitempty"`
}

// NetworkingConfig lists the networks a new container joins.
type NetworkingConfig struct {
	EndpointsConfig map[string]EndpointSettings `json:"EndpointsConfig"`
}

// EndpointSettings configures a container's attachment to one network.
type EndpointSettings struct {
	// Aliases are extra DNS names for the container on the network.
	Aliases []string `json:"Aliases,omitempty"`
	// IPAMConfig, if set, fixes the container's address on the network.
	IPAMConfig *EndpointIPAM `json:"IPAMConfig,omitempty"`
}

// EndpointIPAM is a fixed address on a network.
type EndpointIPAM struct {
	IPv4Address string `json:"IPv4Address,omitempty"`
}

// HostConfig is the host side of a container's configuration.
type HostConfig struct {
	PortBindings  map[string][]PortBinding `json:"PortBindings,omitempty"`
	Mounts        []Mount                  `json:"Mounts,omitempty"`
	RestartPolicy RestartPolicy            `json:"RestartPolicy"`
	Memory        int64                    `json:"Memory,omitempty"`
	// MemorySwap is Memory and swap together; -1 is any amount of swap, and
	// 0 Docker's default, as much swap as Memory.
	MemorySwap int64 `json:"MemorySwap,omitempty"`
	NanoCPUs   int64 `json:"NanoCpus,omitempty"`
	// MemoryReservation is taken back last when memory is short, and
	// CPUShares is the container's weight when the CPU is busy: 1024 is
	// Docker's default.
	MemoryReservation int64 `json:"MemoryReservation,omitempty"`
	CPUShares         int64 `json:"CpuShares,omitempty"`
	// PidsLimit is how many processes and threads the container may have;
	// 0 is no limit.
	PidsLimit int64 `json:"PidsLimit,omitempty"`
	// OomScoreAdj, from -1000 to 1000, makes the kernel kill the container
	// sooner than others when the server runs out of memory, or later.
	OomScoreAdj int `json:"OomScoreAdj,omitempty"`
	// CgroupParent is the cgroup the container's own is made in, such as a
	// systemd slice; empty is Docker's own.
	CgroupParent string     `json:"CgroupParent,omitempty"`
	LogConfig    *LogConfig `json:"LogConfig,omitempty"`
	// NetworkMode is the network the container joins first, by name.
	NetworkMode string `json:"NetworkMode,omitempty"`
	// DNS servers and search domains, which Docker's own resolver forwards
	// names it does not know to.
	DNS       []string `json:"Dns,omitempty"`
	DNSSearch []string `json:"DnsSearch,omitempty"`
	// Privileged gives the container every capability and device. Only the
	// BuildKit daemon on a builder gets it.
	Privileged bool `json:"Privileged,omitempty"`
	// Sysctls are kernel settings of the container's own namespaces, such
	// as net.* ones for its network namespace.
	Sysctls map[string]string `json:"Sysctls,omitempty"`
	// ExtraHosts are name:address lines for the container's hosts file.
	ExtraHosts []string `json:"ExtraHosts,omitempty"`
	Ulimits    []Ulimit `json:"Ulimits,omitempty"`
	// SecurityOpt holds options such as no-new-privileges:true. CapDrop
	// takes capabilities away, or ALL, and CapAdd gives some back.
	SecurityOpt []string `json:"SecurityOpt,omitempty"`
	CapDrop     []string `json:"CapDrop,omitempty"`
	CapAdd      []string `json:"CapAdd,omitempty"`
}

// Ulimit is a limit of the container's processes; -1 is none.
type Ulimit struct {
	Name string `json:"Name"`
	Soft int64  `json:"Soft"`
	Hard int64  `json:"Hard"`
}

// LogConfig is where Docker keeps a container's output.
type LogConfig struct {
	Type   string            `json:"Type"`
	Config map[string]string `json:"Config,omitempty"`
}

// PortBinding binds a container port to a host address.
type PortBinding struct {
	HostIP   string `json:"HostIp,omitempty"`
	HostPort string `json:"HostPort"`
}

// Mount mounts a volume or a host directory into the container.
type Mount struct {
	Type     string `json:"Type"` // "volume" or "bind"
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly,omitempty"`
	// VolumeOptions apply when Docker creates the volume for the mount.
	VolumeOptions *VolumeOptions `json:"VolumeOptions,omitempty"`
}

// VolumeOptions are the settings of a volume a mount creates.
type VolumeOptions struct {
	Labels map[string]string `json:"Labels,omitempty"`
}

// RestartPolicy tells Docker when to restart the container.
type RestartPolicy struct {
	Name string `json:"Name"`
	// MaximumRetryCount bounds the policy on-failure; 0 means no bound.
	MaximumRetryCount int `json:"MaximumRetryCount,omitempty"`
}

// File is a file to write into a new container.
type File struct {
	Path    string
	Content string
}

// CreateContainer creates a container, with its files in it, and returns its
// ID.
func (c *Client) CreateContainer(ctx context.Context, name string, cfg ContainerConfig) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	if cfg.HostConfig.LogConfig == nil {
		cfg.HostConfig.LogConfig = c.limitedLogs(ctx)
	}
	var err error
	if cfg.Labels, err = c.ownLabels(ctx, cfg.Image, cfg.Labels); err != nil {
		return "", fmt.Errorf("create container %s: %w", name, err)
	}
	if err := c.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {name}}, cfg, &out); err != nil {
		return "", fmt.Errorf("create container %s: %w", name, err)
	}
	for _, f := range cfg.Files {
		if err := c.writeFile(ctx, out.ID, f); err != nil {
			// The caller has no ID to clean up with.
			rm, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			return "", errors.Join(fmt.Errorf("write %s into the container: %w", f.Path, err), c.RemoveContainer(rm, out.ID))
		}
	}
	return out.ID, nil
}

// ownLabelPrefix starts the labels DokForge knows its containers by.
const ownLabelPrefix = "dokforge."

// ownLabels are a new container's labels with those of its image that start
// like DokForge's own emptied. Docker gives a container every label of its
// image that the request does not set, and an image is whatever somebody
// built: one that says it is another project's database would be handed that
// database's backup to restore.
func (c *Client) ownLabels(ctx context.Context, image string, labels map[string]string) (map[string]string, error) {
	var out struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	err := c.do(ctx, http.MethodGet, "/images/"+escapeRef(image)+"/json", nil, nil, &out)
	if errors.Is(err, ErrNotFound) {
		return labels, nil // creating the container says so
	}
	if err != nil {
		return nil, err
	}
	for k := range out.Config.Labels {
		if _, set := labels[k]; set || !strings.HasPrefix(strings.ToLower(k), ownLabelPrefix) {
			continue
		}
		if labels = maps.Clone(labels); labels == nil {
			labels = map[string]string{}
		}
		labels[k] = ""
	}
	return labels, nil
}

// limitedLogs is the log settings of a new container: a bounded file if the
// daemon writes files, or nil to leave a driver someone chose alone.
func (c *Client) limitedLogs(ctx context.Context) *LogConfig {
	if !c.LimitLogs {
		return nil
	}
	c.logMu.Lock()
	defer c.logMu.Unlock()
	if c.logDriver == "" {
		info, err := c.Info(ctx)
		if err != nil {
			return nil
		}
		c.logDriver = info.LoggingDriver
	}
	if c.logDriver != "json-file" {
		return nil
	}
	return &LogConfig{Type: c.logDriver, Config: map[string]string{"max-size": LogSize, "max-file": LogFiles}}
}

// ContainerDetails is a container as Docker inspects it.
type ContainerDetails struct {
	ID    string `json:"Id"`
	Name  string `json:"Name"`
	State struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		Restarting bool   `json:"Restarting"`
		ExitCode   int    `json:"ExitCode"`
		OOMKilled  bool   `json:"OOMKilled"`
		Error      string `json:"Error"`
		Pid        int    `json:"Pid"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
	RestartCount int `json:"RestartCount"`
	Config       struct {
		Labels map[string]string `json:"Labels"`
		// StopTimeout is how many seconds it asks for to stop in, if it does.
		StopTimeout *int `json:"StopTimeout"`
	} `json:"Config"`
	HostConfig struct {
		RestartPolicy RestartPolicy `json:"RestartPolicy"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

// IP returns the container's address on a network, or on any network if
// that one is empty or not attached.
func (d ContainerDetails) IP(network string) string {
	if n, ok := d.NetworkSettings.Networks[network]; ok && n.IPAddress != "" {
		return n.IPAddress
	}
	names := make([]string, 0, len(d.NetworkSettings.Networks))
	for name := range d.NetworkSettings.Networks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if ip := d.NetworkSettings.Networks[name].IPAddress; ip != "" {
			return ip
		}
	}
	return ""
}

// InspectContainer returns a container's state and addresses.
func (c *Client) InspectContainer(ctx context.Context, id string) (ContainerDetails, error) {
	var out ContainerDetails
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &out)
	return out, err
}

// StartContainer starts a container. Starting a running one is not an error.
func (c *Client) StartContainer(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil, nil)
}

// ContainerChanges are the files and folders that a container made or changed
// outside its volumes.
func (c *Client) ContainerChanges(ctx context.Context, id string) ([]string, error) {
	var changes []struct {
		Path string `json:"Path"`
		Kind int    `json:"Kind"` // 0 changed, 1 added, 2 deleted
	}
	if err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/changes", nil, nil, &changes); err != nil {
		return nil, fmt.Errorf("read what container %s changed: %w", short(id), err)
	}
	var out []string
	for _, x := range changes {
		if x.Kind != 2 {
			out = append(out, x.Path)
		}
	}
	return out, nil
}

// StopContainer stops a container, killing it after timeout. Stopping a
// stopped one is not an error.
func (c *Client) StopContainer(ctx context.Context, id string, timeout time.Duration) error {
	q := url.Values{"t": {strconv.Itoa(int(timeout.Seconds()))}}
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop", q, nil, nil)
}

// WaitContainer waits until a container stops and returns its exit code.
func (c *Client) WaitContainer(ctx context.Context, id string) (int, error) {
	var out struct {
		StatusCode int `json:"StatusCode"`
		Error      *struct {
			Message string `json:"Message"`
		} `json:"Error"`
	}
	err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/wait", url.Values{"condition": {"not-running"}}, nil, &out)
	if err != nil {
		return 0, fmt.Errorf("wait for container %s: %w", short(id), err)
	}
	if out.Error != nil && out.Error.Message != "" {
		return out.StatusCode, fmt.Errorf("wait for container %s: %s", short(id), out.Error.Message)
	}
	return out.StatusCode, nil
}

// RemoveContainer removes a container, killing it if it still runs. Its
// volumes are kept. Removing a missing container is not an error.
func (c *Client) RemoveContainer(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"1"}}, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// RemoveContainerVolumes force-removes a container and the anonymous
// volumes Docker made for it, such as those its image declares. A container
// that is already gone is not an error.
func (c *Client) RemoveContainerVolumes(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"1"}, "v": {"1"}}, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (c *Client) newRequest(ctx context.Context, method, path string, q url.Values, body any) (*http.Request, error) {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// do sends a request and decodes a JSON response into out, if out is not nil.
// 304 Not Modified (already started or stopped) counts as success.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	req, err := c.newRequest(ctx, method, path, q, body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil
	}
	if resp.StatusCode >= 300 {
		return responseError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func responseError(resp *http.Response) error {
	var body struct {
		Message string `json:"message"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &body) == nil && body.Message != "" {
		msg = body.Message
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ErrNotFound, msg)
	}
	if resp.StatusCode == http.StatusConflict {
		return fmt.Errorf("%w: %s", ErrConflict, msg)
	}
	return fmt.Errorf("docker: %s: %s", resp.Status, msg)
}

// escapeRef escapes an image reference for use in a path. Slashes stay, as
// Docker expects them in repository names.
func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// EnsureNetwork creates a bridge network with the given name and labels
// unless one with that name exists.
func (c *Client) EnsureNetwork(ctx context.Context, name string, labels map[string]string) error {
	err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil, nil)
	if err == nil {
		return nil
	}
	if !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	body := map[string]any{"Name": name, "Driver": "bridge", "Labels": labels}
	err = c.do(ctx, http.MethodPost, "/networks/create", nil, body, nil)
	if errors.Is(err, ErrConflict) {
		return nil // created in the meantime
	}
	if err != nil {
		return fmt.Errorf("create network %s: %w", name, err)
	}
	return nil
}

// ConnectNetwork attaches a running or stopped container to a network,
// reachable there under aliases as well as its name.
func (c *Client) ConnectNetwork(ctx context.Context, network, containerID string, aliases []string) error {
	body := map[string]any{"Container": containerID, "EndpointConfig": EndpointSettings{Aliases: aliases}}
	if err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil, body, nil); err != nil {
		return fmt.Errorf("connect %s to network %s: %w", short(containerID), network, err)
	}
	return nil
}

// ConnectNetworkAt attaches a container to a network at a fixed IPv4
// address.
func (c *Client) ConnectNetworkAt(ctx context.Context, network, containerID, ipv4 string) error {
	body := map[string]any{"Container": containerID, "EndpointConfig": EndpointSettings{IPAMConfig: &EndpointIPAM{IPv4Address: ipv4}}}
	if err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil, body, nil); err != nil {
		return fmt.Errorf("connect %s to network %s at %s: %w", short(containerID), network, ipv4, err)
	}
	return nil
}

// RemoveNetwork removes a network. Removing a missing one is not an error.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
