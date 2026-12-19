package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Lima instance states as reported by `limactl list --json`.
const (
	statusRunning = "Running"
	statusStopped = "Stopped"
)

const sshReadyTimeout = 3 * time.Minute

// Instance is the subset of Lima's instance metadata the controller uses.
type Instance struct {
	Name          string         `json:"name"`
	Hostname      string         `json:"hostname"`
	Status        string         `json:"status"`
	Dir           string         `json:"dir"`
	SSHConfigFile string         `json:"sshConfigFile"`
	SSHLocalPort  int            `json:"sshLocalPort"`
	Protected     bool           `json:"protected"`
	Config        instanceConfig `json:"config"`
}

type instanceConfig struct {
	VMType       string              `json:"vmType"`
	NetworkOpts  instanceNetworkOpts `json:"networkOpts"`
	Mounts       []Mount             `json:"mounts"`
	PortForwards []portForward       `json:"portForwards"`
	SSH          instanceSSH         `json:"ssh"`
	MountInotify bool                `json:"mountInotify"`
	Containerd   instanceContainerd  `json:"containerd"`
}

// Missing/null hostLoopback has Lima's native default: enabled.
type instanceNetworkOpts struct {
	HostLoopback *bool `json:"hostLoopback"`
}

func (n instanceNetworkOpts) hostLoopback() bool {
	return n.HostLoopback == nil || *n.HostLoopback
}

// Lima validates named user-v2 network incompatibility when starting the VM.
func validateInstanceNetwork(c Config, inst Instance) error {
	if !c.HostLoopback && inst.Config.VMType != "vz" {
		return errors.New("lima.networkOpts.hostLoopback: false requires vmType: vz")
	}
	return nil
}

type instanceSSH struct {
	ForwardAgent bool `json:"forwardAgent"`
}

// instanceContainerd mirrors Lima's containerd switches. Both must be off:
// the guest uses Docker CE and does not need Lima's containerd or nerdctl bundle.
type instanceContainerd struct {
	System bool `json:"system"`
	User   bool `json:"user"`
}

// portForward mirrors the Lima rule fields needed to recognise the managed
// "ignore everything" policy. Pointers distinguish "unset" from "false".
type portForward struct {
	GuestIP           string `yaml:"guestIP" json:"guestIP,omitempty"`
	GuestIPMustBeZero *bool  `yaml:"guestIPMustBeZero" json:"guestIPMustBeZero,omitempty"`
	GuestPort         int    `yaml:"guestPort" json:"guestPort,omitempty"`
	GuestPortRange    []int  `yaml:"guestPortRange" json:"guestPortRange,omitempty"`
	HostIP            string `yaml:"hostIP" json:"hostIP,omitempty"`
	HostPort          int    `yaml:"hostPort" json:"hostPort,omitempty"`
	HostPortRange     []int  `yaml:"hostPortRange" json:"hostPortRange,omitempty"`
	Proto             string `yaml:"proto" json:"proto,omitempty"`
	Static            bool   `yaml:"static" json:"static,omitempty"`
	GuestSocket       string `yaml:"-" json:"guestSocket,omitempty"`
	HostSocket        string `yaml:"-" json:"hostSocket,omitempty"`
	Reverse           bool   `yaml:"-" json:"reverse,omitempty"`
	Ignore            bool   `yaml:"-" json:"ignore,omitempty"`
}

// ignoreAllForwards disables Lima's automatic guest-port forwarding so only
// the project's explicit tunnels (and Lima's own SSH port) are exposed.
// guestIPMustBeZero must be explicit: Lima defaults it to true for 0.0.0.0,
// which would leave loopback-bound guest ports auto-forwarded.
func ignoreAllForwards() []portForward {
	no := false
	return []portForward{{GuestIP: "0.0.0.0", GuestIPMustBeZero: &no, Proto: "any", Ignore: true}}
}

// isIgnoreAll recognises ignoreAllForwards after Lima has filled in defaults.
func (p portForward) isIgnoreAll() bool {
	if !p.Ignore || p.GuestIP != "0.0.0.0" || p.Proto != "any" || p.GuestSocket != "" || p.GuestPort != 0 {
		return false
	}
	if p.GuestIPMustBeZero != nil && *p.GuestIPMustBeZero {
		return false
	}
	return len(p.GuestPortRange) == 0 || (len(p.GuestPortRange) == 2 && p.GuestPortRange[0] == 1 && p.GuestPortRange[1] == maxPort)
}

// limaSettings are the Lima settings activation manages, in Lima's field
// names. Every comparison of the instance with the project (drift, the plan
// and status documents, the text diff) is between two of these values.
// PortForwards is the complete, ordered rule list, as in lima.yaml.
type limaSettings struct {
	SSH struct {
		ForwardAgent bool `json:"forwardAgent"`
	} `json:"ssh"`
	MountInotify bool `json:"mountInotify"`
	NetworkOpts  struct {
		HostLoopback bool `json:"hostLoopback"`
	} `json:"networkOpts"`
	Containerd   instanceContainerd `json:"containerd"`
	Mounts       []Mount            `json:"mounts"`
	PortForwards []portForward      `json:"portForwards"`
}

// settings are the instance's current values.
func (c instanceConfig) settings() limaSettings {
	s := limaSettings{MountInotify: c.MountInotify, Containerd: c.Containerd, Mounts: c.Mounts, PortForwards: c.PortForwards}
	s.SSH.ForwardAgent = c.SSH.ForwardAgent
	s.NetworkOpts.HostLoopback = c.NetworkOpts.hostLoopback()
	return s
}

// limaSettings are the values the project wants: its own settings, its rules
// followed by the catch-all ignore rule, and Lima's containerd off.
func (c Config) limaSettings() limaSettings {
	s := limaSettings{MountInotify: c.MountInotify, Mounts: c.Mounts, PortForwards: c.forwardPolicy()}
	s.SSH.ForwardAgent = c.ForwardAgent
	s.NetworkOpts.HostLoopback = c.HostLoopback
	return s
}

// listed keeps the JSON lists as [] rather than null.
func (s limaSettings) listed() limaSettings {
	s.Mounts, s.PortForwards = orEmpty(s.Mounts), orEmpty(s.PortForwards)
	return s
}

// drift names the settings whose current value differs from the desired one,
// as paths below `lima` in the plan and status documents. Lists are compared
// exactly and in order; the result is never nil.
func (current limaSettings) drift(desired limaSettings) []string {
	drift := make([]string, 0)
	for _, setting := range []struct {
		name   string
		inSync bool
	}{
		{"mounts", slices.Equal(current.Mounts, desired.Mounts)},
		{"portForwards", slices.EqualFunc(current.PortForwards, desired.PortForwards, forwardRulesEqual)},
		{"ssh.forwardAgent", current.SSH.ForwardAgent == desired.SSH.ForwardAgent},
		{"mountInotify", current.MountInotify == desired.MountInotify},
		{"networkOpts.hostLoopback", current.NetworkOpts.HostLoopback == desired.NetworkOpts.HostLoopback},
		{"containerd", current.Containerd == desired.Containerd},
	} {
		if !setting.inSync {
			drift = append(drift, setting.name)
		}
	}
	return drift
}

// drift compares the instance with the project (see limaSettings.drift).
func (i Instance) drift(c Config) []string { return i.Config.settings().drift(c.limaSettings()) }

// limaClient wraps the limactl subcommands the controller needs.
type limaClient struct{ r Runner }

// run executes a limactl subcommand. Unlike the generic run helper it reports
// limactl's stderr: limactl never sees credential values, and its messages
// ("cannot edit a running instance", a degraded start, ...) are what the user
// needs to act on.
func (l limaClient) run(ctx context.Context, env []string, args ...string) error {
	result, err := l.r.Run(ctx, Command{Name: "limactl", Args: args, Env: env, Progress: true})
	if err != nil {
		return fmt.Errorf("limactl %s failed: %w", args[0], err)
	}
	if result.Code != 0 {
		if msg := lastLimaMessage(result.Stderr); msg != "" {
			return fmt.Errorf("limactl %s exited with status %d: %s", args[0], result.Code, msg)
		}
		return fmt.Errorf("limactl %s exited with status %d", args[0], result.Code)
	}
	return nil
}

// lastLimaMessage returns the final non-empty stderr line, which is where
// limactl puts its fatal/error summary, stripped of its log prefix.
func lastLimaMessage(stderr string) string {
	// Failure summaries reach the terminal too; do not reintroduce child
	// escape sequences that were stripped from streamed progress.
	var clean strings.Builder
	output := progressOutput{out: &clean}
	_, _ = output.Write([]byte(stderr))
	output.flush()
	lines := strings.Split(strings.TrimSpace(clean.String()), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if _, msg, ok := strings.Cut(line, "msg="); ok {
			return strings.Trim(msg, `"`)
		}
		return line
	}
	return ""
}

func (l limaClient) Stop(ctx context.Context, name string) error {
	return l.run(ctx, nil, "stop", "--tty=false", name)
}

// Start boots the instance. Native rules need Lima's gRPC port forwarder, so
// its SSH forwarder is switched off for this boot.
func (l limaClient) Start(ctx context.Context, c Config) error {
	var env []string
	if c.backend() == Native {
		env = []string{"LIMA_SSH_PORT_FORWARDER=false"}
	}
	return l.run(ctx, env, "start", "--tty=false", c.Instance)
}

// Edit replaces the instance's mounts and forwarding policy, sets SSH agent
// forwarding, inotify and host-loopback access from the project config, and disables
// Lima's containerd. Lima refuses to edit a running instance, so callers stop
// it first.
func (l limaClient) Edit(ctx context.Context, c Config) error {
	expr := ".mounts = " + jsonString(c.Mounts) +
		" | .portForwards = " + jsonString(c.forwardPolicy()) +
		" | .ssh.forwardAgent = " + strconv.FormatBool(c.ForwardAgent) +
		" | .mountInotify = " + strconv.FormatBool(c.MountInotify) +
		" | .networkOpts.hostLoopback = " + strconv.FormatBool(c.HostLoopback) +
		" | .containerd.system = false | .containerd.user = false"
	return l.run(ctx, nil, "edit", "--tty=false", "--set", expr, c.Instance)
}

// Protect marks the instance so `limactl delete` refuses it. Losing the
// shared VM means losing every installed tool and Docker image. Lima only
// warns when it is already protected, so this is safe to repeat.
func (l limaClient) Protect(ctx context.Context, name string) error {
	return l.run(ctx, nil, "protect", name)
}

// checkVersion requires a stable Lima 2.3.0 or newer.
func (l limaClient) checkVersion(ctx context.Context) error {
	text, err := run(ctx, l.r, Command{Name: "limactl", Args: []string{"--version"}})
	if err != nil {
		return err
	}
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return errors.New("cannot determine Lima version; require 2.3.0+")
	}
	// "limactl version 2.3.0", optionally with a v prefix and +build suffix.
	version, _, _ := strings.Cut(strings.TrimPrefix(fields[len(fields)-1], "v"), "+")
	if strings.Contains(version, "-") {
		return errors.New("require a stable Lima version 2.3.0 or newer")
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil || fmt.Sprintf("%d.%d.%d", major, minor, patch) != version {
		return errors.New("invalid Lima version; require 2.3.0+")
	}
	if major < 2 || major == 2 && minor < 3 {
		return errors.New("lima 2.3.0 or newer is required")
	}
	return nil
}

// Discover checks the Lima version and returns the named instance.
func (l limaClient) Discover(ctx context.Context, name string) (Instance, error) {
	if err := l.checkVersion(ctx); err != nil {
		return Instance{}, err
	}
	return l.find(ctx, name)
}

// find returns the named instance from `limactl list --json`.
func (l limaClient) find(ctx context.Context, name string) (Instance, error) {
	text, err := run(ctx, l.r, Command{Name: "limactl", Args: []string{"list", "--json"}})
	if err != nil {
		return Instance{}, err
	}
	dec := json.NewDecoder(strings.NewReader(text))
	for {
		var inst Instance
		if err := dec.Decode(&inst); err != nil {
			if errors.Is(err, io.EOF) {
				return Instance{}, fmt.Errorf("lima instance %q does not exist; create/provision it separately", name)
			}
			return Instance{}, fmt.Errorf("invalid Lima metadata: %w", err)
		}
		if inst.Name != name {
			continue
		}
		if inst.Hostname == "" || inst.Dir == "" || inst.SSHConfigFile == "" ||
			strings.HasPrefix(inst.Hostname, "-") || strings.ContainsAny(inst.Hostname, "\x00\r\n ") {
			return inst, errors.New("incomplete Lima SSH metadata")
		}
		return inst, nil
	}
}

// WaitReady polls until the instance is running and accepts SSH.
func (l limaClient) WaitReady(ctx context.Context, name string) (Instance, error) {
	ctx, cancel := context.WithTimeout(ctx, sshReadyTimeout)
	defer cancel()
	for {
		inst, err := l.find(ctx, name)
		if err == nil && inst.Status == statusRunning {
			if _, err := newGuest(l.r, inst).bash(ctx, "true", ""); err == nil {
				return inst, nil
			}
		}
		select {
		case <-ctx.Done():
			return Instance{}, fmt.Errorf("waiting for guest SSH: %w", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// BackupConfig copies the instance's lima.yaml verbatim before an edit.
func (l limaClient) BackupConfig(inst Instance, dest string) error {
	data, err := os.ReadFile(filepath.Join(inst.Dir, "lima.yaml"))
	if err != nil {
		return fmt.Errorf("back up Lima config: %w", err)
	}
	return atomicWrite(dest, data)
}
