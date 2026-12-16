package main

// This file holds the user-facing JSON documents of status and plan. Like
// projectFile for the configuration, they are wire formats separate from the
// internal Status and Plan values. Their shape mirrors .devvm.yaml
// (portForwarding, localTunnels, reverseTunnels, lima.*), keys are camelCase,
// and Lima's own field names are used wherever Lima has them: the instance
// status/protected flags of `limactl list --json`, and the lima.yaml keys
// mounts, ssh.forwardAgent, mountInotify, networkOpts.hostLoopback, containerd
// and portForwards. Both documents call the project's value of a Lima setting
// "desired" and the instance's value "current". State is emitted in its
// single JSON form (see state.go).

// outputVersion identifies the shape of the plan and status documents. It is
// raised whenever a key is renamed, moved or removed.
const outputVersion = 3

type statusFile struct {
	OutputVersion  int              `json:"outputVersion"`
	Project        string           `json:"project"`
	Instance       string           `json:"instance"`
	Status         string           `json:"status"`
	Protected      bool             `json:"protected"`
	Ready          bool             `json:"ready"`
	Hint           string           `json:"hint,omitempty"`
	State          State            `json:"state"`
	PortForwarding backendSelection `json:"portForwarding"`
	LocalTunnels   tunnelStatusFile `json:"localTunnels"`
	ReverseTunnels tunnelStatusFile `json:"reverseTunnels"`
	NativeForwards nativeStatusFile `json:"nativeForwards"`
	Lima           limaStatus       `json:"lima"`
}

// tunnelFile is one custom forward in the .devvm.yaml field names.
type tunnelFile struct {
	ListenPort int    `json:"listenPort"`
	TargetHost string `json:"targetHost"`
	TargetPort int    `json:"targetPort"`
}

func (f Forward) file() tunnelFile {
	return tunnelFile{ListenPort: f.ListenPort, TargetHost: f.TargetHost, TargetPort: f.TargetPort}
}

func tunnelFiles(forwards []Forward, direction Direction) []tunnelFile {
	files := make([]tunnelFile, 0)
	for _, f := range forwards {
		if f.Direction == direction {
			files = append(files, f.file())
		}
	}
	return files
}

// tunnelStatusFile mirrors localTunnels/reverseTunnels. Healthy means every
// forward of this direction is listening; a section without forwards is healthy.
type tunnelStatusFile struct {
	Healthy  bool                `json:"healthy"`
	Forwards []tunnelForwardFile `json:"forwards"`
}

type tunnelForwardFile struct {
	tunnelFile
	Listening bool `json:"listening"`
}

// compared pairs the project's desired value of a Lima setting with the
// instance's current one, in the vocabulary of the plan document.
type compared[T any] struct {
	Desired T `json:"desired"`
	Current T `json:"current"`
}

// limaStatus has the attributes of the plan's lima sections. Every setting is
// a {desired, current} pair, so status.lima.X.desired is plan.desired.lima.X
// and status.lima.X.current is plan.current.lima.X.
type limaStatus struct {
	// Drift names the settings below whose current value differs.
	Drift []string `json:"drift"`
	SSH   struct {
		ForwardAgent agentStatusFile `json:"forwardAgent"`
	} `json:"ssh"`
	MountInotify compared[bool] `json:"mountInotify"`
	NetworkOpts  struct {
		HostLoopback compared[bool] `json:"hostLoopback"`
	} `json:"networkOpts"`
	// Containerd is not a project setting: the controller always wants both
	// switches off, so desired is constant and any true current value is drift.
	Containerd compared[instanceContainerd] `json:"containerd"`
	// Mounts compares configuration only; it does not probe the guest.
	Mounts compared[[]Mount] `json:"mounts"`
	// PortForwards is the instance's complete, ordered rule list, as in
	// lima.yaml. The health of the project's rules is under nativeForwards.
	PortForwards compared[[]portForward] `json:"portForwards"`
}

// agentStatusFile adds whether the guest has the agent socket this boot.
type agentStatusFile struct {
	Desired   bool `json:"desired"`
	Current   bool `json:"current"`
	Available bool `json:"available"`
}

// nativeStatusFile reports the health of the project's native rules, like
// the tunnel sections. Healthy means every rule is configured and its
// forwarding is set up; a project without native rules is healthy.
type nativeStatusFile struct {
	Healthy  bool                `json:"healthy"`
	Forwards []nativeForwardFile `json:"forwards"`
}

// nativeForwardFile is one of the project's lima.portForwards rules in Lima's
// field names plus its observed forwarding state.
type nativeForwardFile struct {
	portForward
	Configured     bool         `json:"configured"`
	Listening      bool         `json:"listening"`
	State          forwardState `json:"state"`
	GuestListeners []string     `json:"guestListeners"`
}

func (s Status) file() statusFile {
	f := statusFile{
		OutputVersion: outputVersion,
		Project:       s.SelectedProject, Instance: s.Instance, Status: s.VMStatus,
		Protected: s.Protected, Ready: s.Ready, Hint: s.Hint, State: s.State,
		PortForwarding: backendSelection{Backend: s.ForwardingBackend},
		LocalTunnels:   s.tunnelFile(HostToGuest),
		ReverseTunnels: s.tunnelFile(GuestToHost),
	}
	f.Lima.Drift = orEmpty(s.Drift)
	f.Lima.Mounts = compared[[]Mount]{Desired: orEmpty(s.Mounts), Current: orEmpty(s.CurrentMounts)}
	f.Lima.PortForwards = compared[[]portForward]{Desired: orEmpty(s.NativePolicy), Current: orEmpty(s.CurrentPolicy)}
	f.Lima.SSH.ForwardAgent = agentStatusFile(s.SSHAgent)
	f.Lima.MountInotify = compared[bool](s.MountInotify)
	f.Lima.NetworkOpts.HostLoopback = compared[bool](s.HostLoopback)
	f.Lima.Containerd = compared[instanceContainerd]{Current: s.Containerd}
	f.NativeForwards = nativeStatusFile{Healthy: true, Forwards: make([]nativeForwardFile, 0, len(s.NativeForwards))}
	for _, n := range s.NativeForwards {
		f.NativeForwards.Healthy = f.NativeForwards.Healthy && n.ready()
		f.NativeForwards.Forwards = append(f.NativeForwards.Forwards, nativeForwardFile(n))
	}
	return f
}

func (s Status) tunnelFile(direction Direction) tunnelStatusFile {
	t := tunnelStatusFile{Healthy: true, Forwards: make([]tunnelForwardFile, 0)}
	for _, f := range s.Forwards {
		if f.Direction != direction {
			continue
		}
		t.Healthy = t.Healthy && f.Listening
		t.Forwards = append(t.Forwards, tunnelForwardFile{
			tunnelFile: f.Forward.file(),
			Listening:  f.Listening,
		})
	}
	return t
}

// planFile separates the current configuration, the desired configuration and
// the required actions. Configuration attribute names match status and
// .devvm.yaml.
type planFile struct {
	OutputVersion int         `json:"outputVersion"`
	Instance      string      `json:"instance"`
	Status        string      `json:"status"`
	Current       currentPlan `json:"current"`
	Desired       desiredPlan `json:"desired"`
	Changes       planChanges `json:"changes"`
}

// currentPlan contains only known values: project and backend are the
// recorded state and are omitted when nothing is recorded; the Lima settings
// are observed on the instance. Custom tunnel definitions are not persisted,
// so they have no current value.
type currentPlan struct {
	Project        string           `json:"project,omitempty"`
	PortForwarding backendSelection `json:"portForwarding,omitzero"`
	Lima           limaSettings     `json:"lima"`
}

type desiredPlan struct {
	Project        string           `json:"project"`
	PortForwarding backendSelection `json:"portForwarding"`
	LocalTunnels   tunnelPlanFile   `json:"localTunnels"`
	ReverseTunnels tunnelPlanFile   `json:"reverseTunnels"`
	Lima           limaSettings     `json:"lima"`
}

// planChanges is what activation would do. Drift names the Lima settings
// (paths below lima) whose current value differs from the desired one.
type planChanges struct {
	Restart              bool     `json:"restart"`
	Edit                 bool     `json:"edit"`
	Takeover             bool     `json:"takeover"`
	ConfirmationRequired bool     `json:"confirmationRequired"`
	Reasons              []string `json:"reasons"`
	Drift                []string `json:"drift"`
}

type tunnelPlanFile struct {
	Forwards []tunnelFile `json:"forwards"`
}

// limaSettings are the Lima settings activation manages, in Lima's field
// names. PortForwards is the complete, ordered rule list of the instance, as
// in lima.yaml: observed on the current side, generated (the project's rules
// plus the catch-all ignore rule) on the desired side.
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

func newLimaSettings(mounts []Mount, policy []portForward, forwardAgent, mountInotify, hostLoopback bool, containerd instanceContainerd) limaSettings {
	s := limaSettings{MountInotify: mountInotify, Containerd: containerd, Mounts: orEmpty(mounts), PortForwards: orEmpty(policy)}
	s.SSH.ForwardAgent = forwardAgent
	s.NetworkOpts.HostLoopback = hostLoopback
	return s
}

func (p Plan) file() planFile {
	current := p.CurrentConfig
	return planFile{
		OutputVersion: outputVersion,
		Instance:      p.Instance, Status: p.VMStatus,
		Current: currentPlan{
			Project:        p.CurrentProject,
			PortForwarding: backendSelection{Backend: p.CurrentBackend},
			Lima: newLimaSettings(current.Mounts, current.PortForwards, current.SSH.ForwardAgent,
				current.MountInotify, current.NetworkOpts.hostLoopback(), current.Containerd),
		},
		Desired: desiredPlan{
			Project:        p.Project,
			PortForwarding: backendSelection{Backend: p.ForwardingBackend},
			LocalTunnels:   tunnelPlanFile{Forwards: tunnelFiles(p.Forwards, HostToGuest)},
			ReverseTunnels: tunnelPlanFile{Forwards: tunnelFiles(p.Forwards, GuestToHost)},
			// Desired containerd is always off: the guest uses Docker CE.
			Lima: newLimaSettings(p.Mounts, p.NativePolicy, p.ForwardAgent, p.MountInotify, p.HostLoopback, instanceContainerd{}),
		},
		Changes: planChanges{Restart: p.Restart, Edit: p.Edit, Takeover: p.Takeover,
			ConfirmationRequired: p.ConfirmationRequired, Reasons: orEmpty(p.Reasons), Drift: orEmpty(p.Drift)},
	}
}

// orEmpty keeps JSON lists as [] rather than null.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}
