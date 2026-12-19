package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// hasNativeForwards reports whether a rule list can expose guest ports.
func hasNativeForwards(rules []portForward) bool {
	return slices.ContainsFunc(rules, func(p portForward) bool { return !p.isIgnoreAll() })
}

// Lima's own SSH listener is not a project forward, even when the host-agent
// process owns it. Reject collisions before resolver execution or mutation.
func validateInstanceForwards(c Config, inst Instance) error {
	if inst.SSHLocalPort == 0 {
		return nil
	}
	for _, p := range c.NativeForwards {
		if p.GuestPort == inst.SSHLocalPort {
			return errors.New("native target is reserved by Lima's SSH forwarding policy")
		}
		if protocolsOverlap(p.Proto, "tcp") && p.HostPortRange[0] <= inst.SSHLocalPort && p.HostPortRange[1] >= inst.SSHLocalPort {
			// Lima excludes its SSH port from dynamic guest discovery. An
			// identity-mapped range therefore never claims that host port;
			// static, single-port and remapped rules still must be rejected.
			identityRange := !p.Static && p.GuestPortRange[0] < p.GuestPortRange[1] &&
				p.GuestPortRange[0] == p.HostPortRange[0] && p.GuestPortRange[1] == p.HostPortRange[1]
			if !identityRange {
				return errors.New("native host listener overlaps Lima's SSH port")
			}
		}
	}
	return nil
}

func (c Config) forwardPolicy() []portForward {
	rules := append([]portForward{}, c.NativeForwards...)
	return append(rules, ignoreAllForwards()...)
}

func (c *Config) validateNativeForwards() error {
	for i := range c.NativeForwards {
		p := &c.NativeForwards[i]
		if err := normalizeForward(p); err != nil {
			return fmt.Errorf("lima.portForwards[%d]: %w", i, err)
		}
		for _, r := range c.NativeForwards[:i] {
			// Lima 2.3 suppresses dynamic forwarding by guest port alone when
			// a static rule covers it, regardless of protocol or guest IP.
			if p.Static != r.Static && rangesOverlap(p.GuestPortRange, r.GuestPortRange) {
				return errors.New("static and dynamic native rules must not overlap guest ports; Lima suppresses dynamic forwarding by port")
			}
			if !protocolsOverlap(p.Proto, r.Proto) {
				continue
			}
			hostOverlap := p.HostIP == r.HostIP && rangesOverlap(p.HostPortRange, r.HostPortRange)
			guestOverlap := guestIPsOverlap(*p, r) && rangesOverlap(p.GuestPortRange, r.GuestPortRange)
			if hostOverlap || guestOverlap {
				return errors.New("native forwarding rules must not have overlapping mappings")
			}
		}
	}
	return nil
}

func normalizeForward(p *portForward) error {
	if p.Ignore || p.Reverse || p.GuestSocket != "" || p.HostSocket != "" {
		return errors.New("socket, reverse and user-defined ignore rules are not supported")
	}
	if p.GuestIP == "" {
		p.GuestIP = "127.0.0.1"
		if p.GuestIPMustBeZero != nil && *p.GuestIPMustBeZero {
			p.GuestIP = "0.0.0.0"
		}
	}
	if p.HostIP == "" {
		p.HostIP = "127.0.0.1"
	}
	guestIP, hostIP := net.ParseIP(p.GuestIP), net.ParseIP(p.HostIP)
	if guestIP == nil {
		return errors.New("guestIP must be an IP address")
	}
	if hostIP == nil || !hostIP.IsLoopback() {
		return errors.New("hostIP must be a loopback IP address")
	}
	p.GuestIP, p.HostIP = guestIP.String(), hostIP.String()
	if p.GuestIPMustBeZero == nil {
		zero := p.GuestIP == "0.0.0.0"
		p.GuestIPMustBeZero = &zero
	}
	if *p.GuestIPMustBeZero && p.GuestIP != "0.0.0.0" {
		return errors.New("guestIPMustBeZero requires guestIP: 0.0.0.0")
	}
	if p.Proto == "" {
		p.Proto = "any"
	}
	if p.Proto != "tcp" && p.Proto != "udp" && p.Proto != "any" {
		return errors.New("proto must be tcp, udp or any")
	}
	var err error
	if p.GuestPortRange, err = portSpan("guest", p.GuestPort, p.GuestPortRange, []int{1, maxPort}); err != nil {
		return err
	}
	if p.HostPortRange, err = portSpan("host", p.HostPort, p.HostPortRange, slices.Clone(p.GuestPortRange)); err != nil {
		return err
	}
	if err := validatePortRange(p.GuestPortRange, 1); err != nil {
		return fmt.Errorf("guestPortRange: %w", err)
	}
	if err := validatePortRange(p.HostPortRange, minUnprivilegedPort); err != nil {
		return fmt.Errorf("hostPortRange: %w", err)
	}
	if p.GuestPortRange[1]-p.GuestPortRange[0] != p.HostPortRange[1]-p.HostPortRange[0] {
		return errors.New("guest and host ranges must contain the same number of ports")
	}
	if p.Static && (p.Proto != "tcp" || p.GuestPortRange[0] != p.GuestPortRange[1]) {
		return errors.New("static forwarding requires explicit proto: tcp and a single port")
	}
	// Canonicalize equivalent single-port and one-element-range declarations.
	p.GuestPort, p.HostPort = 0, 0
	if p.GuestPortRange[0] == p.GuestPortRange[1] {
		p.GuestPort, p.HostPort = p.GuestPortRange[0], p.HostPortRange[0]
	}
	return nil
}

// portSpan resolves a rule's single port and/or [first, last] range to a
// range; fallback applies when the rule gives neither.
func portSpan(side string, port int, span, fallback []int) ([]int, error) {
	switch {
	case port != 0 && len(span) > 0 && span[0] != port:
		return nil, fmt.Errorf("%sPort must match the start of %sPortRange", side, side)
	case len(span) > 0:
		return span, nil
	case port != 0:
		return []int{port, port}, nil
	}
	return fallback, nil
}

func validatePortRange(r []int, min int) error {
	if len(r) != 2 {
		return errors.New("must contain exactly two ports")
	}
	if r[0] < min || r[1] > maxPort || r[0] > r[1] || r[0] == 22 || r[1] == 22 {
		return fmt.Errorf("must be ordered within %d..65535 and must not use port 22 as an endpoint", min)
	}
	return nil
}
func protocolsOverlap(a, b string) bool { return a == b || a == "any" || b == "any" }
func rangesOverlap(a, b []int) bool     { return a[0] <= b[1] && b[0] <= a[1] }
func guestIPsOverlap(a, b portForward) bool {
	return a.GuestIP == b.GuestIP || a.GuestIP == "0.0.0.0" || b.GuestIP == "0.0.0.0" || a.GuestIP == "127.0.0.1" && b.GuestIP == "::1" || b.GuestIP == "127.0.0.1" && a.GuestIP == "::1"
}

func forwardRulesEqual(actual, desired portForward) bool {
	if desired.isIgnoreAll() {
		return actual.isIgnoreAll() && !actual.Static && !actual.Reverse && actual.HostSocket == ""
	}
	return normalizeForward(&actual) == nil && normalizeForward(&desired) == nil && jsonString(actual) == jsonString(desired)
}

// forwarding sets up and inspects the project's two forwarding mechanisms:
// reverse SSH tunnels and Lima's native rules. The rules themselves are
// written by the controller's stopped-instance edit.
type forwarding struct {
	runner Runner
	inst   Instance
	socket string // control socket of the reverse-tunnel master
}

func (f forwarding) Apply(ctx context.Context, c Config) error {
	if err := (tunnels{r: f.runner, inst: f.inst, socket: f.socket}).Start(ctx, c.Forwards); err != nil {
		return err
	}
	if len(c.NativeForwards) == 0 {
		return nil
	}
	// Per-rule status does not cover the catch-all ignore rule or extra
	// instance rules; readiness requires the complete policy.
	if !slices.EqualFunc(f.inst.Config.PortForwards, c.forwardPolicy(), forwardRulesEqual) {
		return errors.New("instance forwarding policy does not match the project")
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		statuses, err := f.Check(ctx, c)
		if err != nil {
			return err
		}
		if nativeReady(statuses) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("native forwarding listeners are not established (check for occupied ports)")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

type forwardState string

const (
	waitingForGuest       forwardState = "waiting for guest listener"
	missingListener       forwardState = "listener missing"
	forwardingUnavailable forwardState = "forwarding not established"
	listenerEstablished   forwardState = "listening"
	notInspected          forwardState = "not inspected"
)

// NativeForwardStatus is one of the project's lima.portForwards rules, in
// Lima's field names, with its observed forwarding state. Rules with no guest
// service are waiting, not failures. No application is probed.
type NativeForwardStatus struct {
	portForward
	Configured     bool         `json:"configured"`
	Listening      bool         `json:"listening"`
	State          forwardState `json:"state"`
	GuestListeners []string     `json:"guestListeners"`
}

// ready describes forwarding setup, not target application health. Unknown
// states and unconfigured rules are deliberately not considered ready.
func (s NativeForwardStatus) ready() bool {
	return s.Configured && (s.State == waitingForGuest || s.State == listenerEstablished)
}

func nativeReady(statuses []NativeForwardStatus) bool {
	return !slices.ContainsFunc(statuses, func(s NativeForwardStatus) bool { return !s.ready() })
}

// uninspectedForwards lists the project's native rules before their listeners
// are inspected, which is all a stopped VM allows. Lima applies the first
// matching rule, so a rule is configured only if the instance carries it at
// the same position; elsewhere (say after the catch-all) it would be shadowed.
func uninspectedForwards(c Config, inst Instance) []NativeForwardStatus {
	actual := inst.Config.PortForwards
	statuses := make([]NativeForwardStatus, 0, len(c.NativeForwards))
	for i, p := range c.NativeForwards {
		statuses = append(statuses, NativeForwardStatus{portForward: p, State: notInspected, GuestListeners: []string{},
			Configured: i < len(actual) && forwardRulesEqual(actual[i], p)})
	}
	return statuses
}

// Check reports, per native rule, whether the host listeners Lima should have
// opened exist. A static rule always has one; a dynamic rule has one for each
// matching guest listener.
func (f forwarding) Check(ctx context.Context, c Config) ([]NativeForwardStatus, error) {
	if len(c.NativeForwards) == 0 {
		return []NativeForwardStatus{}, nil
	}
	guest, err := newGuest(f.runner, f.inst).Listeners(ctx)
	if err != nil {
		return nil, err
	}
	return f.check(ctx, c, guest)
}

// check is Check for guest listeners that were already listed.
func (f forwarding) check(ctx context.Context, c Config, guest []guestListener) ([]NativeForwardStatus, error) {
	statuses := uninspectedForwards(c, f.inst)
	if len(statuses) == 0 {
		return statuses, nil
	}
	host, err := f.listeners(ctx, c)
	if err != nil {
		return nil, err
	}
	for i := range statuses {
		s := &statuses[i]
		if s.Static {
			s.Listening = host[listenerKey("static", "tcp", s.HostIP, s.HostPort)]
			s.State = missingListener
		} else {
			s.State = waitingForGuest
			forwarded := true
			for _, l := range guest {
				if !s.forwards(l) || l.port == 22 || l.port == f.inst.SSHLocalPort {
					continue
				}
				s.GuestListeners = append(s.GuestListeners, l.proto+":"+l.addr)
				hostPort := l.port + s.HostPortRange[0] - s.GuestPortRange[0]
				forwarded = forwarded && host[listenerKey("dynamic", l.proto, s.HostIP, hostPort)]
			}
			if len(s.GuestListeners) > 0 {
				s.Listening, s.State = forwarded, forwardingUnavailable
			}
		}
		if s.Listening {
			s.State = listenerEstablished
		}
	}
	return statuses, nil
}

// forwards reports whether the rule covers a guest listener.
func (p portForward) forwards(l guestListener) bool {
	if !protocolsOverlap(l.proto, p.Proto) || l.port < p.GuestPortRange[0] || l.port > p.GuestPortRange[1] {
		return false
	}
	if l.ip == "*" {
		return true
	}
	addr := net.ParseIP(l.ip)
	if addr == nil {
		return false
	}
	return addr.IsUnspecified() || l.ip == p.GuestIP || l.ip == "::1" && p.GuestIP == "127.0.0.1" ||
		p.GuestIP == "0.0.0.0" && !*p.GuestIPMustBeZero
}

// listenerKey identifies a host listener by the Lima process that owns it
// ("dynamic": the host agent, "static": its SSH master), protocol and address.
func listenerKey(owner, proto, ip string, port int) string {
	return owner + ":" + proto + ":" + net.JoinHostPort(ip, strconv.Itoa(port))
}

// hostAgentPID identifies the controlled Lima host-agent generation.
func hostAgentPID(dir string) (int, error) {
	data, err := os.ReadFile(filepath.Join(dir, "ha.pid"))
	if err != nil {
		return 0, fmt.Errorf("read Lima host-agent PID: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, errors.New("invalid Lima host-agent PID")
	}
	return pid, nil
}

// listeners returns the host sockets owned by Lima's forwarding processes,
// keyed as in listenerKey. It checks OS socket ownership, not just whether an
// arbitrary process answers on a port.
func (f forwarding) listeners(ctx context.Context, c Config) (map[string]bool, error) {
	pid, err := hostAgentPID(f.inst.Dir)
	if err != nil {
		return nil, err
	}
	text, err := run(ctx, f.runner, Command{Name: "ps", Args: []string{"-p", strconv.Itoa(pid), "-o", "comm="}})
	if err != nil || !strings.Contains(text, "limactl") {
		return nil, errors.New("lima host agent is unavailable")
	}
	host := make(map[string]bool)
	if err := f.addListeners(ctx, host, "dynamic", pid); err != nil {
		return nil, err
	}
	if slices.ContainsFunc(c.NativeForwards, func(p portForward) bool { return p.Static }) {
		if pid, err = f.sshMasterPID(ctx); err != nil {
			return nil, err
		}
		if err := f.addListeners(ctx, host, "static", pid); err != nil {
			return nil, err
		}
	}
	return host, nil
}

// sshMasterPID identifies Lima's SSH control master, which owns static forwards.
func (f forwarding) sshMasterPID(ctx context.Context) (int, error) {
	r, err := f.runner.Run(ctx, Command{Name: "ssh", Args: []string{"-F", f.inst.SSHConfigFile, "-o", "BatchMode=yes", "-O", "check", f.inst.Hostname}})
	if err != nil || r.Code != 0 {
		return 0, errors.New("lima's static SSH forwarding master is unavailable")
	}
	// OpenSSH answers "Master running (pid=1234)" on stderr.
	_, value, _ := strings.Cut(r.Stderr, "pid=")
	value, _, _ = strings.Cut(value, ")")
	pid, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || pid <= 0 {
		return 0, errors.New("cannot determine Lima's static SSH master PID")
	}
	return pid, nil
}

// addListeners records the TCP listeners and UDP sockets of one process.
// lsof supports both protocols on macOS and Linux; -F prints one field per
// line, starting each socket with its file descriptor ("f").
func (f forwarding) addListeners(ctx context.Context, host map[string]bool, owner string, pid int) error {
	r, err := f.runner.Run(ctx, Command{Name: "lsof", Args: []string{"-nP", "-a", "-p", strconv.Itoa(pid), "-iTCP", "-iUDP", "-FPTn"}})
	if err != nil {
		return fmt.Errorf("inspect native listeners (lsof is required): %w", err)
	}
	if r.Code > 1 {
		return errors.New("lsof could not inspect native listeners")
	}
	var proto, addr, state string
	record := func() {
		connected := strings.Contains(addr, "->")
		if addr != "" && !connected && (proto == "udp" || proto == "tcp" && state == "LISTEN") {
			host[owner+":"+proto+":"+addr] = true
		}
		proto, addr, state = "", "", ""
	}
	for _, line := range strings.Split(r.Stdout, "\n") {
		switch {
		case strings.HasPrefix(line, "f"):
			record()
		case strings.HasPrefix(line, "P"):
			proto = strings.ToLower(line[1:])
		case strings.HasPrefix(line, "n"):
			addr = line[1:]
		case strings.HasPrefix(line, "TST="):
			state = line[4:]
		}
	}
	record()
	return nil
}
