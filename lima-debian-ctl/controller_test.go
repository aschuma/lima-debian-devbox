package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeMachine struct {
	inst                 Instance
	calls                []Command
	project              string
	payload              string
	failProvision        bool
	failResolver         bool
	failHelper           bool
	brokenLoader         bool
	guestPortBusy        bool
	agentSocketMissing   bool
	boot                 string
	nativeGuestListeners string
	nativeHostListeners  string
	reversePorts         []string // guest ports of the running tunnel master
}

// guestListeners is the guest's ss output: the configured native listeners
// plus one per reverse tunnel, unless sshd could not bind them.
func (f *fakeMachine) guestListeners() string {
	out := f.nativeGuestListeners
	for _, port := range f.reversePorts {
		if !f.guestPortBusy {
			out += "tcp LISTEN 0 128 127.0.0.1:" + port + " 0.0.0.0:*\n"
		}
	}
	return out
}

// activate computes one reconciliation and applies it, like the CLI does.
func activate(t *testing.T, a Controller, ctx context.Context, c Config, approved bool) (State, error) {
	t.Helper()
	rec, err := a.plan(ctx, c)
	if err != nil {
		return State{}, err
	}
	return a.Activate(ctx, c, rec, approved)
}

func (f *fakeMachine) Run(_ context.Context, c Command) (Result, error) {
	f.calls = append(f.calls, c)
	if c.Name == "ps" {
		return Result{Stdout: "limactl\n"}, nil
	}
	if c.Name == "lsof" {
		return Result{Stdout: f.nativeHostListeners}, nil
	}
	if c.Name == "resolver" {
		if f.failResolver {
			return Result{Code: 1, Stderr: "SECRET=never-log"}, nil
		}
		return Result{Stdout: "TOKEN=secret\rONLY_NEW=new\r"}, nil
	}
	if c.Name == "limactl" {
		switch c.Args[0] {
		case "--version":
			return Result{Stdout: "limactl version 2.3.0\n"}, nil
		case "list":
			return Result{Stdout: jsonString(f.inst) + "\n"}, nil
		case "stop":
			f.inst.Status = "Stopped"
			f.project = ""
			f.payload = "" // model orderly systemd credential cleanup
			return Result{}, nil
		case "start":
			f.inst.Status = "Running"
			f.project = ""
			f.boot = "new-boot"
			return Result{}, nil
		case "protect":
			f.inst.Protected = true
			return Result{}, nil
		case "edit":
			expression, ok := strings.CutSuffix(c.Args[3], " | .containerd.system = false | .containerd.user = false")
			if !ok {
				return Result{}, fmt.Errorf("edit expression does not disable Lima containerd")
			}
			f.inst.Config.Containerd = instanceContainerd{}
			expression, loopback, ok := strings.Cut(expression, " | .networkOpts.hostLoopback = ")
			if !ok {
				return Result{}, fmt.Errorf("edit expression lacks networkOpts.hostLoopback")
			}
			enabled, err := strconv.ParseBool(loopback)
			if err != nil {
				return Result{}, err
			}
			f.inst.Config.NetworkOpts.HostLoopback = &enabled
			expression, inotify, ok := strings.Cut(expression, " | .mountInotify = ")
			if !ok {
				return Result{}, fmt.Errorf("edit expression lacks mountInotify")
			}
			if f.inst.Config.MountInotify, err = strconv.ParseBool(inotify); err != nil {
				return Result{}, err
			}
			expression, agent, ok := strings.Cut(expression, " | .ssh.forwardAgent = ")
			if !ok {
				return Result{}, fmt.Errorf("edit expression lacks ssh.forwardAgent")
			}
			if f.inst.Config.SSH.ForwardAgent, err = strconv.ParseBool(agent); err != nil {
				return Result{}, err
			}
			mounts, forwards, ok := strings.Cut(strings.TrimPrefix(expression, ".mounts = "), " | .portForwards = ")
			if !ok {
				return Result{}, fmt.Errorf("invalid edit expression")
			}
			if err := json.Unmarshal([]byte(mounts), &f.inst.Config.Mounts); err != nil {
				return Result{}, err
			}
			f.inst.Config.PortForwards = nil
			if err := json.Unmarshal([]byte(forwards), &f.inst.Config.PortForwards); err != nil {
				return Result{}, err
			}
			return Result{}, nil
		}
	}
	if c.Name == "ssh" {
		remote := c.Args[len(c.Args)-1]
		// Tunnel master: start (-M) and control queries (-O check/exit) succeed.
		for i, arg := range c.Args {
			if arg == "-M" {
				f.reversePorts = nil
			}
			if arg == "-R" { // 127.0.0.1:GUESTPORT:host:port
				f.reversePorts = append(f.reversePorts, strings.Split(c.Args[i+1], ":")[1])
			}
		}
		if slices.Contains(c.Args, "-M") || slices.Contains(c.Args, "-O") {
			return Result{Stderr: "Master running (pid=6001)"}, nil
		}
		switch {
		case strings.Contains(remote, "section boot"):
			// The combined probe: a failed command leaves no section.
			out := "@@project\n" + f.project + "\n"
			if !f.failHelper {
				out += "@@boot\n" + f.boot + "\n"
			}
			if !f.brokenLoader {
				out += "@@login\n" + f.project + "\n"
			}
			if f.inst.Config.SSH.ForwardAgent && !f.agentSocketMissing {
				out += "@@agent\n\n"
			}
			return Result{Stdout: out + "@@listeners\n" + f.guestListeners()}, nil
		case strings.Contains(remote, "guest check"):
			if f.failHelper {
				return Result{Code: 127}, nil
			}
			return Result{Stdout: f.boot + "\n"}, nil
		case strings.Contains(remote, "guest clear"):
			f.project = ""
			f.payload = ""
			return Result{}, nil
		case strings.Contains(remote, "guest motd"):
			if strings.Contains(c.Input, "secret") {
				return Result{}, fmt.Errorf("motd leaked a value")
			}
			return Result{}, nil
		case strings.Contains(remote, "guest provision"):
			if f.failProvision {
				return Result{Code: 1}, nil
			}
			f.payload = c.Input
			for _, line := range strings.Split(c.Input, "\n") {
				if strings.HasPrefix(line, "export LIMA_DEBIAN_CTL_PROJECT='") {
					f.project = strings.TrimSuffix(strings.TrimPrefix(line, "export LIMA_DEBIAN_CTL_PROJECT='"), "'")
				}
			}
			return Result{}, nil
		case strings.Contains(remote, "guest status"):
			return Result{Stdout: f.project + "\n"}, nil
		case strings.Contains(remote, listListeners):
			return Result{Stdout: f.guestListeners()}, nil
		case strings.Contains(remote, "guest exec"):
			return Result{Code: 17}, nil
		case remote == "/bin/bash --noprofile --norc -c 'true'":
			return Result{}, nil
		}
	}
	return Result{}, fmt.Errorf("unexpected fake command %s %v", c.Name, c.Args)
}
func testController(t *testing.T) (Controller, Config, *fakeMachine) {
	t.Helper()
	c := testConfig(t, "project-a")
	c.Environment.Resolver = []string{"resolver"}
	c.ForwardAgent = true
	dir := filepath.Join(t.TempDir(), "instance")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lima.yaml"), []byte("mounts: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	inst := Instance{Name: "devbox", Hostname: "lima-devbox", Status: "Running", Dir: dir, SSHConfigFile: filepath.Join(dir, "ssh.config"),
		// Lima's builtin default: rootless containerd on.
		Config: instanceConfig{VMType: "vz", Containerd: instanceContainerd{User: true}}}
	fake := &fakeMachine{inst: inst, boot: "old-boot"}
	store := Store{Dir: t.TempDir(), Socket: filepath.Join(t.TempDir(), "socket")}
	return Controller{Runner: fake, Store: store}, c, fake
}

// onlyInspected fails if anything but Lima metadata queries ran: no resolver,
// no guest command and no mutation.
func onlyInspected(t *testing.T, f *fakeMachine) {
	t.Helper()
	for _, call := range f.calls {
		if call.Name != "limactl" || (call.Args[0] != "list" && call.Args[0] != "--version") {
			t.Fatalf("performed work beyond inspection: %s %v", call.Name, call.Args)
		}
	}
}

func countCalls(f *fakeMachine, name, first string) int {
	n := 0
	for _, c := range f.calls {
		if c.Name == name && len(c.Args) > 0 && c.Args[0] == first {
			n++
		}
	}
	return n
}
func TestActivationRequiresApprovalBeforeResolverOrMutation(t *testing.T) {
	a, c, f := testController(t)
	if _, err := activate(t, a, context.Background(), c, false); err == nil {
		t.Fatal("activation without approval succeeded")
	}
	onlyInspected(t, f)
}
func TestActivateSwitchAndRefresh(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	state, err := activate(t, a, ctx, c, true)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "ready" || state.BootID != "new-boot" {
		t.Fatal("not ready")
	}
	if countCalls(f, "limactl", "stop") != 1 || countCalls(f, "limactl", "edit") != 1 || countCalls(f, "limactl", "start") != 1 {
		t.Fatal("incorrect lifecycle")
	}
	if !strings.Contains(f.payload, "export TOKEN='secret'") {
		t.Fatal("environment not provisioned")
	}
	b, err := os.ReadFile(filepath.Join(a.Store.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret") {
		t.Fatal("secret persisted in host state")
	}
	if _, err := activate(t, a, ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if countCalls(f, "limactl", "stop") != 1 {
		t.Fatal("same-project refresh restarted VM")
	}
	c.Project = "project-b"
	c.Mounts[0].Guest = "/work/project-b"
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if f.project != "project-b" || countCalls(f, "limactl", "stop") != 2 || f.inst.Config.Mounts[0].Guest != "/work/project-b" {
		t.Fatal("project switch failed")
	}
	if err := a.Provision(ctx, c); err != nil {
		t.Fatal(err)
	}
	if countCalls(f, "limactl", "stop") != 2 {
		t.Fatal("provision restarted VM")
	}
}
func TestResolverFailureDoesNotDisruptActiveProject(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	f.failResolver = true
	if err := a.Provision(ctx, c); err == nil {
		t.Fatal("resolver failure ignored")
	}
	if f.project != c.Project || countCalls(f, "limactl", "stop") != 1 {
		t.Fatal("resolver failure disrupted session")
	}
}
func TestProvisionFailureLeavesIncompleteState(t *testing.T) {
	a, c, f := testController(t)
	f.failProvision = true
	if _, err := activate(t, a, context.Background(), c, true); err == nil {
		t.Fatal("failure ignored")
	}
	state, err := a.Store.load()
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "incomplete" || f.project != "" {
		t.Fatal("failure left ready state")
	}
}
func TestManualRestartInvalidatesReadinessAndSessionExitCode(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	code, err := a.Session(ctx, c, []string{"some-command", "a b"}, false)
	if err != nil || code != 17 {
		t.Fatal("session exit status not preserved")
	}
	f.boot = "another-boot"
	f.project = ""
	if err := a.Provision(ctx, c); err == nil {
		t.Fatal("accepted stale boot state")
	}
}
func TestStopAndLock(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	state, err := a.Stop(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "stopped" || f.inst.Status != "Stopped" || f.project != "" {
		t.Fatal("stop did not clear session")
	}
	unlock, err := a.Store.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := a.Store.lock(); err == nil {
		t.Fatal("concurrent mutation allowed")
	}
}
func TestPlanDoesNotExecuteResolver(t *testing.T) {
	a, c, f := testController(t)
	if _, err := a.plan(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	onlyInspected(t, f)
}

func TestLoginShellLoaderIsPartOfReadiness(t *testing.T) {
	a, c, f := testController(t)
	f.brokenLoader = true
	if _, err := activate(t, a, context.Background(), c, true); err == nil {
		t.Fatal("activation reported ready although login shells do not load the environment")
	}
	state, err := a.Store.load()
	if err != nil || state.Phase != "incomplete" {
		t.Fatal("broken loader did not leave an incomplete phase")
	}
}

func TestGuestToHostForwardMustListen(t *testing.T) {
	a, c, f := testController(t)
	c.Forwards = []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}}
	f.guestPortBusy = true
	if _, err := activate(t, a, context.Background(), c, true); err == nil {
		t.Fatal("silent -R bind failure was accepted")
	}
}

func TestStoppedVMMountReplacementRequiresApproval(t *testing.T) {
	a, c, f := testController(t)
	f.inst.Status = "Stopped"
	rec, err := a.plan(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Plan.Restart || !rec.Plan.Edit || !rec.Plan.ConfirmationRequired {
		t.Fatalf("stopped VM mount replacement must still require confirmation: %+v", rec.Plan)
	}
}

func TestStatusReportsForwardsAndAgent(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	c.Forwards = []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}}
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	s, err := a.Status(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Ready || !s.TunnelsHealthy || len(s.Forwards) != 1 || !s.Forwards[0].Listening || s.Forwards[0].GuestPort != 1080 {
		t.Fatalf("healthy status not reported: %+v", s)
	}
	if !s.Desired.SSH.ForwardAgent || !s.Current.SSH.ForwardAgent || !s.AgentAvailable {
		t.Fatalf("agent forwarding not reported as working: %+v", s)
	}

	// The -R listener disappears inside the guest: master alive, forward dead.
	f.guestPortBusy = true
	s, err = a.Status(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if s.Ready || s.TunnelsHealthy || s.Forwards[0].Listening || !strings.Contains(s.Hint, "not listening") {
		t.Fatalf("dead forward not reported: %+v", s)
	}
	f.guestPortBusy = false

	// Degraded Lima start: forwardAgent is set but the guest has no socket.
	f.agentSocketMissing = true
	s, err = a.Status(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Current.SSH.ForwardAgent || s.AgentAvailable || !strings.Contains(s.Hint, "agent socket missing") {
		t.Fatalf("missing agent socket not reported: %+v", s)
	}
}

func TestActivateProtectsInstanceOnce(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	if f.inst.Protected {
		t.Fatal("fake starts protected")
	}
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if !f.inst.Protected || countCalls(f, "limactl", "protect") != 1 {
		t.Fatalf("instance not protected exactly once: protected=%v calls=%d", f.inst.Protected, countCalls(f, "limactl", "protect"))
	}
	// Already protected: no second call.
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	if countCalls(f, "limactl", "protect") != 1 {
		t.Fatal("protect repeated for an already protected instance")
	}
	s, err := a.Status(ctx, c)
	if err != nil || !s.Protected {
		t.Fatalf("status does not report protection: %v %v", s.Protected, err)
	}
}

func TestUnpreparedRunningGuestIsNotStopped(t *testing.T) {
	a, c, f := testController(t)
	f.failHelper = true
	if _, err := activate(t, a, context.Background(), c, true); err == nil {
		t.Fatal("missing guest helper accepted")
	}
	if countCalls(f, "limactl", "stop") != 0 || countCalls(f, "limactl", "edit") != 0 || countCalls(f, "limactl", "start") != 0 {
		t.Fatal("unprepared VM was disrupted")
	}
	for _, call := range f.calls {
		if call.Name == "resolver" {
			t.Fatal("resolver was run for an unprepared VM")
		}
	}
}

func TestHostLoopbackRequiresVZBeforeMutation(t *testing.T) {
	a, c, f := testController(t)
	c.HostLoopback = false
	f.inst.Config.VMType = "qemu"
	if _, err := activate(t, a, context.Background(), c, true); err == nil || !strings.Contains(err.Error(), "requires vmType: vz") {
		t.Fatalf("accepted unsupported hostLoopback: %v", err)
	}
	onlyInspected(t, f)
	// Enabling the native default does not restrict other drivers.
	c.HostLoopback = true
	if _, err := a.plan(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

// A record written before the forwarding mode was recorded cannot prove what
// the VM was started with.
func TestStateWithoutBackendRequiresActivation(t *testing.T) {
	a, c, _ := testController(t)
	ctx := context.Background()
	state, err := activate(t, a, ctx, c, true)
	if err != nil {
		t.Fatal(err)
	}
	state.PortForwarding = backendSelection{}
	if err := a.Store.save(state); err != nil {
		t.Fatal(err)
	}
	if _, err := a.requireActive(ctx, c); err == nil || !strings.Contains(err.Error(), "backend") {
		t.Fatalf("accepted readiness without knowing the previous backend: %v", err)
	}
	rec, err := a.plan(ctx, c)
	if err != nil || !rec.Plan.Restart {
		t.Fatalf("unrecorded backend did not plan reactivation: %+v, %v", rec.Plan, err)
	}
}

// State has one camelCase JSON form; a corrupt file is an error, not a reset.
func TestStateFormat(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	want := State{Project: "p", Root: "/r", ConfigHash: "h", Phase: PhaseReady, BootID: "b", PortForwarding: backendSelection{Backend: Native}, HostAgentPID: 7}
	if err := store.save(want); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(store.statePath())
	if err != nil || strings.Contains(string(data), "_") || !strings.Contains(string(data), `"configHash": "h"`) {
		t.Fatalf("unexpected state format: %s, %v", data, err)
	}
	if state, err := store.load(); err != nil || state != want {
		t.Fatalf("state did not round-trip: %+v, %v", state, err)
	}
	if text := jsonString(State{}); strings.Contains(text, "portForwarding") {
		t.Fatalf("empty state reports a backend: %s", text)
	}
	if err := os.WriteFile(store.statePath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.load(); err == nil {
		t.Fatal("loaded a corrupt state file")
	}
}

func TestRollbackUnknownStateStopsPossibleNativeExposure(t *testing.T) {
	a, c, f := nativeController(t)
	f.inst.Config.PortForwards = c.forwardPolicy()
	c.NativeForwards = nil
	a.Runner = runnerFunc(func(ctx context.Context, cmd Command) (Result, error) {
		if cmd.Name == "limactl" && cmd.Args[0] == "list" {
			return Result{}, errors.New("metadata unavailable")
		}
		return f.Run(ctx, cmd)
	})
	if err := a.rollback(c, Instance{}); err != nil {
		t.Fatal(err)
	}
	if countCalls(f, "limactl", "stop") != 1 || f.inst.Status != statusStopped {
		t.Fatal("uncertain cleanup did not stop possible native exposure")
	}
}

func TestRollbackUnknownVMStatusStopsAndClearsCredentials(t *testing.T) {
	a, c, f := testController(t)
	f.inst.Config.PortForwards = c.forwardPolicy()
	f.inst.Status = "Broken"
	f.project = c.Project
	f.payload = "dummy credentials"
	if err := a.rollback(c, f.inst); err != nil {
		t.Fatal(err)
	}
	if f.inst.Status != statusStopped || f.payload != "" {
		t.Fatal("uncertain VM status did not trigger shutdown cleanup")
	}
}

func TestWaitReadyFailurePreservesLastKnownInstance(t *testing.T) {
	a, c, f := testController(t)
	if _, err := activate(t, a, context.Background(), c, true); err != nil {
		t.Fatal(err)
	}
	a.Runner = runnerFunc(func(ctx context.Context, cmd Command) (Result, error) {
		if cmd.Name == "limactl" && cmd.Args[0] == "list" {
			return Result{}, errors.New("metadata unavailable")
		}
		return f.Run(ctx, cmd)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	inst, err := a.switchInstance(ctx, c, Plan{}, f.inst)
	if err == nil || inst.Name != c.Instance || inst.SSHConfigFile != f.inst.SSHConfigFile {
		t.Fatalf("failed readiness lost last known instance: %+v, %v", inst, err)
	}
}

func TestActivationReadinessFailureStopsWhenDiscoveryIsUnavailable(t *testing.T) {
	a, c, f := nativeController(t)
	if _, err := activate(t, a, context.Background(), c, true); err != nil {
		t.Fatal(err)
	}
	nativePolicy := c.forwardPolicy()
	stops := countCalls(f, "limactl", "stop")
	c.NativeForwards = nil
	unavailable := false
	a.Runner = runnerFunc(func(ctx context.Context, cmd Command) (Result, error) {
		if cmd.Name == "limactl" && cmd.Args[0] == "list" && unavailable {
			return Result{}, errors.New("metadata unavailable")
		}
		r, err := f.Run(ctx, cmd)
		if cmd.Name == "limactl" && cmd.Args[0] == "start" {
			// Model a global override restoring native allow rules at startup,
			// followed by both readiness and rollback discovery becoming unavailable.
			f.inst.Config.PortForwards = nativePolicy
			unavailable = true
		}
		return r, err
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := activate(t, a, ctx, c, true); err == nil {
		t.Fatal("ignored failed readiness")
	}
	if f.inst.Status != statusStopped || countCalls(f, "limactl", "stop") != stops+2 {
		t.Fatal("failed transition left possible native exposure running")
	}
	state, err := a.Store.load()
	if err != nil || state.Phase != PhaseIncomplete {
		t.Fatalf("failed transition lost incomplete state: %+v, %v", state, err)
	}
}

func TestRollbackUnknownStateReportsFailedStop(t *testing.T) {
	a, c, f := testController(t)
	a.Runner = runnerFunc(func(ctx context.Context, cmd Command) (Result, error) {
		if cmd.Name == "limactl" && cmd.Args[0] == "list" {
			return Result{}, errors.New("metadata unavailable")
		}
		if cmd.Name == "limactl" && cmd.Args[0] == "stop" {
			return Result{Code: 1, Stderr: "stop blocked"}, nil
		}
		return f.Run(ctx, cmd)
	})
	err := a.rollback(c, Instance{})
	if err == nil || !strings.Contains(err.Error(), "stop blocked") {
		t.Fatalf("uncertain cleanup hid stop failure: %v", err)
	}
}

// Every managed Lima setting is applied by activation and reported by status;
// a change in the project or behind the controller's back plans an approved
// edit and restart.
func TestManagedSettingsAreAppliedAndDriftRestarts(t *testing.T) {
	for _, tt := range []struct {
		name    string
		project func(*Config)         // nil: not a project setting
		drift   func(*instanceConfig) // changes the instance behind our back
	}{
		{"ssh.forwardAgent", func(c *Config) { c.ForwardAgent = false }, func(i *instanceConfig) { i.SSH.ForwardAgent = true }},
		{"mountInotify", func(c *Config) { c.MountInotify = true }, func(i *instanceConfig) { i.MountInotify = false }},
		{"networkOpts.hostLoopback", func(c *Config) { c.HostLoopback = false }, func(i *instanceConfig) { i.NetworkOpts.HostLoopback = nil }},
		// The fake starts with Lima's default, rootless containerd on.
		{"containerd", nil, func(i *instanceConfig) { i.Containerd.User = true }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, c, f := testController(t)
			ctx := context.Background()
			// reconcile expects the named drift, applies it and checks the result.
			reconcile := func(step string) {
				t.Helper()
				rec, err := a.plan(ctx, c)
				if err != nil || !rec.Plan.Edit || !rec.Plan.Restart || !rec.Plan.ConfirmationRequired || !slices.Contains(rec.Plan.Drift, tt.name) {
					t.Fatalf("%s did not plan an approved edit and restart: %+v, %v", step, rec.Plan, err)
				}
				if _, err := a.Activate(ctx, c, rec, true); err != nil {
					t.Fatal(err)
				}
				s, err := a.Status(ctx, c)
				if err != nil || !s.Ready || len(s.Drift) != 0 {
					t.Fatalf("%s was not applied: %+v, %v", step, s, err)
				}
				if rec, err = a.plan(ctx, c); err != nil || rec.Plan.pending() {
					t.Fatalf("%s is not idempotent: %+v, %v", step, rec.Plan, err)
				}
			}
			if _, err := activate(t, a, ctx, c, true); err != nil {
				t.Fatal(err)
			}
			if tt.project != nil {
				tt.project(&c)
				reconcile("project change")
			}
			tt.drift(&f.inst.Config)
			if s, err := a.Status(ctx, c); err != nil || s.Ready || !slices.Contains(s.Drift, tt.name) {
				t.Fatalf("status ignored instance drift: %+v, %v", s, err)
			}
			reconcile("instance drift")
			// Agent forwarding is the only credential path: no key is ever uploaded.
			for _, call := range f.calls {
				if call.Name == "ssh" && strings.Contains(call.Args[len(call.Args)-1], "ssh-key") {
					t.Fatal("controller uploads SSH keys")
				}
			}
		})
	}
}
