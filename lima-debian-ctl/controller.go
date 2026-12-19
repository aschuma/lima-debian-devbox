package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const cleanupTimeout = 20 * time.Second

// limaDriftReason prefixes the plan reason that names the differing Lima settings.
const limaDriftReason = "Lima settings differ from the project: "

// Controller orchestrates one active project on a reusable Lima instance.
type Controller struct {
	Runner Runner
	Store  Store
}

func (a Controller) lima() limaClient          { return limaClient{r: a.Runner} }
func (a Controller) guest(inst Instance) guest { return newGuest(a.Runner, inst) }
func (a Controller) tunnels(inst Instance) tunnels {
	return tunnels{r: a.Runner, inst: inst, socket: a.Store.Socket}
}
func (a Controller) backupPath() string { return filepath.Join(a.Store.Dir, "lima-before-edit.yaml") }

func (a Controller) forwarding(inst Instance) forwarding {
	return forwarding{runner: a.Runner, inst: inst, socket: a.Store.Socket}
}

// errNoGuestHelpers wraps a failure to reach the Ansible-installed guest helper.
func errNoGuestHelpers(err error) error {
	return fmt.Errorf("guest helpers unavailable; apply Ansible --tags project-session first: %w", err)
}

// Plan is the internal, non-secret summary of what activation would do. Its
// user-facing JSON shape is planFile (see status.go).
type Plan struct {
	Project        string
	Instance       string
	VMStatus       string
	CurrentProject string
	// Recorded and inferred local forwarding modes.
	CurrentBackend    Backend
	ForwardingBackend Backend
	// The instance's Lima settings and the ones the project wants; Drift
	// names those that differ.
	Current, Desired limaSettings
	Drift            []string
	Forwards         []Forward     // reverse tunnels
	NativeForwards   []portForward // the project's rules, without the catch-all
	Restart          bool
	Edit             bool
	Takeover         bool
	// ConfirmationRequired: replacing mounts is the consequential step even
	// when the VM is stopped.
	ConfirmationRequired bool
	Reasons              []string
}

// Reconciliation holds the observations used to build the plan. Activate uses
// the same plan the caller used to request approval.
type Reconciliation struct {
	Plan     Plan
	Instance Instance
	State    State
}

func (a Controller) plan(ctx context.Context, c Config) (Reconciliation, error) {
	state, err := a.Store.load()
	if err != nil {
		return Reconciliation{}, err
	}
	inst, err := a.lima().Discover(ctx, c.Instance)
	if err != nil {
		return Reconciliation{}, err
	}
	if inst.Status != statusRunning && inst.Status != statusStopped {
		return Reconciliation{}, fmt.Errorf("instance is %s; resolve its state manually first", inst.Status)
	}
	if err := validateInstanceNetwork(c, inst); err != nil {
		return Reconciliation{}, err
	}
	if err := validateInstanceForwards(c, inst); err != nil {
		return Reconciliation{}, err
	}
	current, desired := inst.Config.settings(), c.limaSettings()
	backendChanged := state.PortForwarding.Backend != c.backend()
	drift := current.drift(desired)
	nativeChanged := len(drift) > 0
	edit := nativeChanged || backendChanged
	switching := !state.matches(c)
	restart := inst.Status == statusRunning && (edit || switching || state.Phase != PhaseReady)
	reasons := make([]string, 0)
	if nativeChanged {
		reasons = append(reasons, limaDriftReason+strings.Join(drift, ", "))
	}
	if backendChanged {
		reasons = append(reasons, "local forwarding backend changed or was not recorded")
	}
	if switching {
		reasons = append(reasons, "project switch or initial takeover")
	}
	if state.Phase != PhaseReady {
		reasons = append(reasons, "previous activation is not ready")
	}
	if c.backend() == Native && inst.Status == statusRunning {
		transportMatches := state.Phase == PhaseReady && hostAgentCurrent(state, inst)
		if transportMatches {
			boot, err := a.guest(inst).BootID(ctx)
			transportMatches = err == nil && boot == state.BootID
		}
		if !transportMatches {
			restart = true
			reasons = append(reasons, "restart required to establish native gRPC transport for this boot")
		}
	}
	takeover := state.Project == ""
	return Reconciliation{
		Plan: Plan{
			Project: c.Project, Instance: c.Instance, VMStatus: inst.Status,
			CurrentProject: state.Project, CurrentBackend: state.PortForwarding.Backend, ForwardingBackend: c.backend(),
			Current: current, Desired: desired, Drift: drift,
			Forwards: c.Forwards, NativeForwards: c.NativeForwards,
			Restart: restart, Edit: edit, Takeover: takeover, Reasons: reasons,
			ConfirmationRequired: restart || edit || takeover,
		},
		Instance: inst,
		State:    state,
	}, nil
}

// Activate applies rec. The caller must have obtained approval when
// rec.Plan.ConfirmationRequired. Once it records "activating", a failure
// triggers best-effort cleanup and an attempt to record "incomplete".
func (a Controller) Activate(ctx context.Context, c Config, rec Reconciliation, approved bool) (state State, err error) {
	p, inst := rec.Plan, rec.Instance
	if p.ConfirmationRequired && !approved {
		return state, errors.New("activation requires approval (--yes): it replaces mounts/forwarding and may stop the running VM")
	}
	// Refuse an unprepared running VM before stopping or changing anything.
	if inst.Status == statusRunning {
		if _, err := a.guest(inst).BootID(ctx); err != nil {
			return state, errNoGuestHelpers(err)
		}
	}
	if c.backend() == Native {
		if _, err := run(ctx, a.Runner, Command{Name: "lsof", Args: []string{"-v"}}); err != nil {
			return state, fmt.Errorf("native forwarding requires host lsof: %w", err)
		}
	}
	// Resolve before disrupting the old session; values never enter host state.
	upload, err := resolveEnvironment(ctx, a.Runner, c)
	if err != nil {
		return state, err
	}
	if p.Takeover || p.Edit {
		if err := a.lima().BackupConfig(inst, a.backupPath()); err != nil {
			return state, err
		}
	}
	// The shared VM carries every installed tool and image; guard it against
	// an accidental `limactl delete` before touching it.
	if !inst.Protected {
		if err := a.lima().Protect(ctx, c.Instance); err != nil {
			return state, err
		}
		inst.Protected = true
	}
	state = State{Project: c.Project, Root: c.Root, ConfigHash: configHash(c), PortForwarding: backendSelection{Backend: c.backend()}, Phase: PhaseActivating}
	if err := a.Store.save(state); err != nil {
		return state, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, a.rollback(c, inst))
			state.Phase = PhaseIncomplete
			err = errors.Join(err, a.Store.save(state))
		}
	}()

	if err = a.tunnels(inst).Stop(ctx); err != nil {
		return state, err
	}
	if inst, err = a.switchInstance(ctx, c, p, inst); err != nil {
		return state, err
	}
	if state.BootID, err = a.installProject(ctx, c, inst, upload); err != nil {
		return state, err
	}
	if c.backend() == Native {
		state.HostAgentPID, err = hostAgentPID(inst.Dir)
		if err != nil {
			return state, err
		}
	}
	state.Phase = PhaseReady
	return state, a.Store.save(state)
}

// switchInstance brings the VM to a running state with the project's mounts,
// restarting only when the plan requires it.
func (a Controller) switchInstance(ctx context.Context, c Config, p Plan, inst Instance) (Instance, error) {
	lima := a.lima()
	if p.Restart {
		_ = a.guest(inst).Clear(ctx) // best effort; orderly shutdown cleanup is authoritative
		if err := lima.Stop(ctx, c.Instance); err != nil {
			return inst, err
		}
		inst.Status = statusStopped
	}
	if p.Edit {
		if err := lima.Edit(ctx, c); err != nil {
			return inst, err
		}
	}
	if inst.Status != statusRunning {
		if err := lima.Start(ctx, c); err != nil {
			return inst, err
		}
		inst.Status = statusRunning
	}
	current, err := lima.WaitReady(ctx, c.Instance)
	if err != nil {
		return inst, err
	}
	if len(current.drift(c)) > 0 {
		return current, errors.New("lima mount/forwarding configuration did not match the project after activation")
	}
	return current, nil
}

// installProject provisions the environment, opens tunnels and verifies
// both loading paths. It returns the guest boot ID that readiness is tied to.
func (a Controller) installProject(ctx context.Context, c Config, inst Instance, p payload) (string, error) {
	g := a.guest(inst)
	bootID, err := g.BootID(ctx)
	if err != nil {
		return "", errNoGuestHelpers(err)
	}
	_ = g.PruneMounts(ctx) // cosmetic: stale mountpoint dirs from previous projects
	if err := g.Provision(ctx, p); err != nil {
		return "", err
	}
	if err := a.forwarding(inst).Apply(ctx, c); err != nil {
		return "", err
	}
	return bootID, a.verifyEnvironment(ctx, inst, c)
}

// rollback removes whatever a failed activation may have installed.
func (a Controller) rollback(c Config, inst Instance) error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	current, discoverErr := a.lima().Discover(ctx, c.Instance)
	if discoverErr == nil {
		inst = current
	}
	tunnelErr := a.tunnels(inst).Stop(ctx)
	uncertain := discoverErr != nil || inst.Status != statusRunning && inst.Status != statusStopped
	var clearErr error
	// If discovery failed or the VM status is unknown, prioritize stopping over
	// another slow SSH attempt. Shutdown provides authoritative credential cleanup.
	if !uncertain && inst.Status == statusRunning {
		clearErr = a.guest(inst).Clear(ctx)
	}
	mustStop := uncertain || c.backend() == Native || hasNativeForwards(inst.Config.PortForwards)
	if !mustStop {
		return errors.Join(tunnelErr, clearErr)
	}
	if inst.Status != statusStopped || uncertain {
		if err := a.lima().Stop(ctx, c.Instance); err != nil {
			return errors.Join(tunnelErr, clearErr, discoverErr, fmt.Errorf("cleanup could not stop VM forwarding: %w", err))
		}
	}
	// A successful stop resolves discovery uncertainty and provides the
	// shutdown fallback for any failed explicit credential removal.
	return tunnelErr
}

// verifyEnvironment checks the helper path (used by exec/shell) and the real
// login-shell path (used by plain SSH and IDE backends).
func (a Controller) verifyEnvironment(ctx context.Context, inst Instance, c Config) error {
	probe, _ := a.guest(inst).Probe(ctx) // a failed probe is empty and matches nothing
	return probe.environmentError(c)
}

// errRestarted: the guest's boot ID is not the one recorded at activation.
var errRestarted = errors.New("VM was restarted or guest helpers are unavailable; run activate")

// staleState explains why the recorded activation does not cover this
// project configuration.
func staleState(c Config, state State) error {
	switch {
	case !state.matches(c):
		return fmt.Errorf("active project is %q, not %q; run activate here to switch", state.Project, c.Project)
	case state.ConfigHash != configHash(c):
		return errors.New("project configuration changed since activation; run activate")
	case state.PortForwarding.Backend != c.backend():
		return errors.New("forwarding backend changed or was not recorded; run activate")
	case state.Phase != PhaseReady:
		return fmt.Errorf("project is not ready (phase %q); run activate", state.Phase)
	}
	return nil
}

// staleInstance explains why the instance is no longer as activation left it,
// from host-side facts only.
func staleInstance(c Config, state State, inst Instance) error {
	drift := inst.drift(c)
	switch {
	case inst.Status != statusRunning:
		return errors.New("VM state has drifted; run activate")
	case len(drift) > 0:
		return fmt.Errorf("VM state has drifted (lima: %s); run activate", strings.Join(drift, ", "))
	case c.backend() == Native && !hostAgentCurrent(state, inst):
		return errors.New("native transport is not ready or host agent restarted; run activate")
	}
	return nil
}

// requireActive checks the recorded configuration, current Lima settings and
// guest boot. It does not check environment markers or listeners.
func (a Controller) requireActive(ctx context.Context, c Config) (Instance, error) {
	state, err := a.Store.load()
	if err != nil {
		return Instance{}, err
	}
	if err := staleState(c, state); err != nil {
		return Instance{}, err
	}
	inst, err := a.lima().Discover(ctx, c.Instance)
	if err != nil {
		return inst, err
	}
	if err := staleInstance(c, state, inst); err != nil {
		return inst, err
	}
	if boot, err := a.guest(inst).BootID(ctx); err != nil || boot != state.BootID {
		return inst, errRestarted
	}
	return inst, nil
}

// hostAgentCurrent reports whether the host agent that set up native
// forwarding at activation is still the one running.
func hostAgentCurrent(state State, inst Instance) bool {
	pid, err := hostAgentPID(inst.Dir)
	return err == nil && pid == state.HostAgentPID
}

// Provision refreshes the active project's environment without a restart.
func (a Controller) Provision(ctx context.Context, c Config) error {
	inst, err := a.requireActive(ctx, c)
	if err != nil {
		return err
	}
	p, err := resolveEnvironment(ctx, a.Runner, c)
	if err != nil {
		return err
	}
	if err := a.guest(inst).Provision(ctx, p); err != nil {
		return err
	}
	return a.verifyEnvironment(ctx, inst, c)
}

// Stop removes the project's credentials and tunnels and stops the VM.
func (a Controller) Stop(ctx context.Context, c Config) (State, error) {
	state, err := a.Store.load()
	if err != nil {
		return state, err
	}
	if !state.matches(c) {
		return state, errors.New("refusing to stop another project's or an unmanaged VM")
	}
	inst, err := a.lima().Discover(ctx, c.Instance)
	if err != nil {
		return state, err
	}
	if inst.Status != statusRunning && inst.Status != statusStopped {
		return state, fmt.Errorf("cannot stop instance in state %s", inst.Status)
	}
	state.Phase = PhaseStopping
	if err := a.Store.save(state); err != nil {
		return state, err
	}
	if err := a.tunnels(inst).Stop(ctx); err != nil {
		return state, fmt.Errorf("%w; VM left running in phase %q: run activate or stop again", err, state.Phase)
	}
	var clearErr error
	if inst.Status == statusRunning {
		// Still stop the guest if explicit removal fails: orderly systemd cleanup
		// is the fallback, and leaving old processes running is worse than a stop.
		clearErr = a.guest(inst).Clear(ctx)
		if err := a.lima().Stop(ctx, c.Instance); err != nil {
			return state, err
		}
	}
	state.Phase = PhaseStopped
	if err := a.Store.save(state); err != nil {
		return state, err
	}
	if clearErr != nil {
		return state, errors.New("VM stopped, but explicit credential removal failed; verify guest cleanup service")
	}
	return state, nil
}

// Status is the internal, non-secret health summary for the selected project.
// Its user-facing JSON shape is statusFile (see status.go).
type Status struct {
	Instance          string
	VMStatus          string
	Protected         bool
	SelectedProject   string
	State             State
	Ready             bool
	Hint              string
	ForwardingBackend Backend
	TunnelsHealthy    bool
	Forwards          []ForwardStatus
	NativeForwards    []NativeForwardStatus
	// The instance's Lima settings and the ones the project wants; Drift
	// names those that differ. Mounts compare configuration only.
	Current, Desired limaSettings
	Drift            []string
	// AgentAvailable: the guest has Lima's agent socket this boot.
	AgentAvailable bool
}

// ForwardStatus is one reverse tunnel and whether its guest listener is bound.
type ForwardStatus struct {
	Forward
	Listening bool `json:"listening"`
}

func (a Controller) Status(ctx context.Context, c Config) (Status, error) {
	state, err := a.Store.load()
	if err != nil {
		return Status{}, err
	}
	inst, err := a.lima().Discover(ctx, c.Instance)
	if err != nil {
		return Status{}, err
	}
	s := Status{Instance: c.Instance, VMStatus: inst.Status, Protected: inst.Protected, SelectedProject: c.Project, State: state, ForwardingBackend: c.backend(),
		NativeForwards: uninspectedForwards(c, inst),
		Current:        inst.Config.settings(), Desired: c.limaSettings(), Drift: inst.drift(c),
		Forwards: make([]ForwardStatus, 0, len(c.Forwards))}
	for _, f := range c.Forwards {
		s.Forwards = append(s.Forwards, ForwardStatus{Forward: f})
	}
	if inst.Status != statusRunning {
		s.Hint = "VM is not running; run activate"
		return s, nil
	}
	// Everything the guest can tell is read over one SSH connection.
	probe, probeErr := a.guest(inst).Probe(ctx)
	activeErr := staleState(c, state)
	if activeErr == nil {
		activeErr = staleInstance(c, state, inst)
	}
	if activeErr == nil && probe.BootID != state.BootID {
		activeErr = errRestarted
	}
	envErr := probe.environmentError(c)
	s.AgentAvailable = probe.Agent
	alive := len(c.Forwards) == 0 || a.tunnels(inst).Alive(ctx)
	s.TunnelsHealthy = alive
	for i := range s.Forwards {
		s.Forwards[i].Listening = alive && listensTCP(probe.Listeners, s.Forwards[i].GuestPort)
		s.TunnelsHealthy = s.TunnelsHealthy && s.Forwards[i].Listening
	}
	// On an inspection error the configured rules stay listed as not inspected.
	var native []NativeForwardStatus
	var nativeErr error
	switch {
	case len(c.NativeForwards) == 0:
	case probeErr != nil || !probe.Inspected:
		nativeErr = errors.New("guest listeners could not be inspected; run activate")
	default:
		if native, nativeErr = a.forwarding(inst).check(ctx, c, probe.Listeners); nativeErr == nil {
			s.NativeForwards = native
		}
	}
	if !nativeReady(native) {
		nativeErr = errors.New("native forwarding listener is not established; run activate")
	}
	s.Ready = activeErr == nil && envErr == nil && s.TunnelsHealthy && nativeErr == nil
	switch {
	case activeErr != nil:
		s.Hint = activeErr.Error()
	case envErr != nil:
		s.Hint = envErr.Error() + "; run provision"
	case nativeErr != nil:
		s.Hint = nativeErr.Error()
	case !alive:
		s.Hint = "project tunnels are down; run activate"
	case !s.TunnelsHealthy:
		s.Hint = "a project forward is not listening; run activate"
	case c.ForwardAgent && !s.Current.SSH.ForwardAgent:
		s.Hint = "ssh.forwardAgent is not set on the instance; run activate"
	case c.ForwardAgent && !s.AgentAvailable:
		s.Hint = "SSH agent socket missing in the guest (degraded Lima start?); restart with activate"
	}
	return s, nil
}

// Session opens the project shell or runs command in the guest and returns
// the remote exit status.
func (a Controller) Session(ctx context.Context, c Config, command []string, shell bool) (int, error) {
	inst, err := a.requireActive(ctx, c)
	if err != nil {
		return 1, err
	}
	g := a.guest(inst)
	if project, err := g.Project(ctx); err != nil || project != c.Project {
		return 1, errors.New("project environment is missing; run provision")
	}
	if len(c.Forwards) > 0 && !a.tunnels(inst).Alive(ctx) {
		return 1, errors.New("project tunnels are unavailable; run activate")
	}
	return g.Session(ctx, c, command, shell)
}
