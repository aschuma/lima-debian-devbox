package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
)

const guestHelper = "/usr/local/bin/lima-debian-ctl-guest"

// guest runs commands inside one instance over SSH, using Lima's generated
// SSH config but never Lima's shared control master.
type guest struct {
	r    Runner
	inst Instance
}

func newGuest(r Runner, inst Instance) guest { return guest{r: r, inst: inst} }

// sshArgs returns connection options for a one-off, forward-free session.
func (g guest) sshArgs() []string {
	return []string{
		"-F", g.inst.SSHConfigFile,
		// Our own connections: no reuse of Lima's master (and its stale
		// group/env state), no inherited forwards.
		"-S", "none", "-o", "ControlMaster=no", "-o", "ClearAllForwardings=yes",
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
	}
}

// bash runs script under a bare bash (no profile) with input on stdin.
func (g guest) bash(ctx context.Context, script, input string) (string, error) {
	args := append(g.sshArgs(), g.inst.Hostname, "/bin/bash --noprofile --norc -c "+shellQuote(script))
	out, err := run(ctx, g.r, Command{Name: "ssh", Args: args, Input: input})
	return strings.TrimSpace(out), err
}

func (g guest) helper(ctx context.Context, subcommand, input string) (string, error) {
	return g.bash(ctx, guestHelper+" "+subcommand, input)
}

// BootID verifies the helper and cleanup service are installed and returns
// the guest's boot ID, which changes on every (re)start.
func (g guest) BootID(ctx context.Context) (string, error) {
	return g.helper(ctx, "check", "")
}

// Provision installs the environment file and the banner.
func (g guest) Provision(ctx context.Context, p payload) error {
	if _, err := g.helper(ctx, "provision", p.Environment); err != nil {
		return err
	}
	_, err := g.helper(ctx, "motd", p.MOTD)
	return err
}

// Clear removes the environment file.
func (g guest) Clear(ctx context.Context) error {
	_, err := g.helper(ctx, "clear", "")
	return err
}

// PruneMounts removes empty, unmounted leftover directories under /work.
func (g guest) PruneMounts(ctx context.Context) error {
	_, err := g.helper(ctx, "prune-mounts", "")
	return err
}

// Project returns the project marker from the installed environment file.
func (g guest) Project(ctx context.Context) (string, error) {
	return g.helper(ctx, "status", "")
}

// agentSocket is where Lima links the forwarded host SSH agent in the guest.
const agentSocket = "/run/host-services/ssh-auth.sock"

// guestProbe is one observation of the guest, gathered over a single SSH
// connection. A value is empty when its command failed.
type guestProbe struct {
	BootID  string // changes on every (re)start; needs the guest helper
	Project string // marker in the installed environment file
	// LoginProject is the marker as a real login shell sees it: the path plain
	// SSH sessions and IDE backends take, not the helper's sourcing.
	LoginProject string
	// Agent: Lima's forwarded agent socket exists this boot. It can be missing
	// even with ssh.forwardAgent set, e.g. after a degraded Lima start.
	Agent     bool
	Listeners []guestListener
	Inspected bool // the listeners could be listed
}

// probeScript prints "@@name" followed by the output of each command that
// succeeded; a failed command leaves no section.
const probeScript = `section() { name=$1; shift; out=$("$@") && printf '@@%s\n%s\n' "$name" "$out"; }
section boot ` + guestHelper + ` check
section project ` + guestHelper + ` status
section login /bin/bash -lc 'printf %s "$LIMA_DEBIAN_CTL_PROJECT"'
section agent test -S ` + agentSocket + `
section listeners ` + listListeners + `
true`

func (g guest) Probe(ctx context.Context) (guestProbe, error) {
	out, err := g.bash(ctx, probeScript, "")
	if err != nil {
		return guestProbe{}, err
	}
	sections := make(map[string]string)
	name := ""
	for _, line := range strings.Split(out, "\n") {
		if marker, ok := strings.CutPrefix(line, "@@"); ok {
			name, sections[marker] = marker, ""
		} else if name != "" {
			sections[name] += line + "\n"
		}
	}
	_, agent := sections["agent"]
	listeners, inspected := sections["listeners"]
	return guestProbe{
		BootID: strings.TrimSpace(sections["boot"]), Project: strings.TrimSpace(sections["project"]),
		LoginProject: strings.TrimSpace(sections["login"]), Agent: agent,
		Listeners: parseGuestListeners(listeners), Inspected: inspected,
	}, nil
}

// environmentError checks both ways the project environment is loaded.
func (p guestProbe) environmentError(c Config) error {
	if p.Project != c.Project {
		return errors.New("guest environment readiness check failed")
	}
	if p.LoginProject != c.Project {
		return errors.New("login shells do not load the project environment; re-apply Ansible --tags project-session")
	}
	return nil
}

// guestListener is one listening socket in the guest, as reported by ss.
type guestListener struct {
	proto, addr, ip string
	port            int
}

// listListeners enumerates the guest's actual TCP and UDP listeners.
const listListeners = "/usr/bin/ss -Hlnut"

func (g guest) Listeners(ctx context.Context) ([]guestListener, error) {
	out, err := g.bash(ctx, listListeners, "")
	if err != nil {
		return nil, fmt.Errorf("inspect guest listeners: %w", err)
	}
	return parseGuestListeners(out), nil
}

func parseGuestListeners(ss string) []guestListener {
	var listeners []guestListener
	for _, line := range strings.Split(ss, "\n") {
		cols := strings.Fields(line)
		if len(cols) < 5 {
			continue
		}
		ip, portText, err := net.SplitHostPort(cols[4])
		if err != nil {
			continue
		}
		if port, err := strconv.Atoi(portText); err == nil {
			listeners = append(listeners, guestListener{proto: cols[0], addr: cols[4], ip: ip, port: port})
		}
	}
	return listeners
}

// listensTCP reports whether a TCP listener exists on the guest port. sshd
// only warns when a -R listener cannot bind, so tunnels are checked explicitly.
func listensTCP(listeners []guestListener, port int) bool {
	return slices.ContainsFunc(listeners, func(l guestListener) bool { return l.proto == "tcp" && l.port == port })
}

// Session attaches the terminal to the project shell or to command, run
// through the helper so the project environment and workdir are verified
// guest-side. The remote exit status is returned.
func (g guest) Session(ctx context.Context, c Config, command []string, shell bool) (int, error) {
	remote := guestHelper + " exec " + shellQuote(c.Project) + " " + shellQuote(c.workDir())
	if shell {
		remote += " --shell"
	} else {
		remote += " --"
		for _, arg := range command {
			remote += " " + shellQuote(arg)
		}
	}
	args := g.sshArgs()
	// A TTY lets Ctrl-C reach the remote command instead of only killing ssh.
	if shell || stdinIsTerminal() {
		args = append(args, "-t")
	}
	args = append(args, g.inst.Hostname, remote)
	result, err := g.r.Run(ctx, Command{Name: "ssh", Args: args, Interactive: true})
	return result.Code, err
}
