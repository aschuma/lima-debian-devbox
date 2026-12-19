package main

// This file holds the user-facing JSON documents of status and plan. Like
// projectFile for the configuration, they are wire formats separate from the
// internal Status and Plan values. Their shape mirrors .devvm.yaml
// (reverseTunnels, lima.*), with additional diagnostic portForwarding metadata.
// Keys are camelCase,
// and Lima's own field names are used wherever Lima has them: the instance
// status/protected flags of `limactl list --json`, and the lima.yaml keys
// mounts, ssh.forwardAgent, mountInotify, networkOpts.hostLoopback, containerd
// and portForwards. Both documents call the project's value of a Lima setting
// "desired" and the instance's value "current". State is emitted in its
// single JSON form (see state.go).

// outputVersion identifies the shape of the plan and status documents. It is
// raised whenever a key is renamed, moved or removed.
const outputVersion = 6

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
	ReverseTunnels tunnelStatusFile `json:"reverseTunnels"`
	NativeForwards nativeStatusFile `json:"nativeForwards"`
	Lima           limaStatus       `json:"lima"`
}

// tunnelStatusFile mirrors reverseTunnels. Healthy means every tunnel is
// listening; a project without tunnels is healthy.
type tunnelStatusFile struct {
	Healthy  bool            `json:"healthy"`
	Forwards []ForwardStatus `json:"forwards"`
}

// compared pairs the project's desired value of a Lima setting with the
// instance's current one, in the vocabulary of the plan document.
type compared[T any] struct {
	Desired T `json:"desired"`
	Current T `json:"current"`
}

func pair[T any](desired, current T) compared[T] {
	return compared[T]{Desired: desired, Current: current}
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

// agentStatusFile adds whether the guest has the agent socket this boot
// (/run/host-services/ssh-auth.sock).
type agentStatusFile struct {
	Desired   bool `json:"desired"`
	Current   bool `json:"current"`
	Available bool `json:"available"`
}

// nativeStatusFile reports the health of the project's native rules, like
// the tunnel section. Healthy means every rule is configured and its
// forwarding is set up; a project without native rules is healthy.
type nativeStatusFile struct {
	Healthy  bool                  `json:"healthy"`
	Forwards []NativeForwardStatus `json:"forwards"`
}

func (s Status) file() statusFile {
	current, desired := s.Current.listed(), s.Desired.listed()
	f := statusFile{
		OutputVersion: outputVersion,
		Project:       s.SelectedProject, Instance: s.Instance, Status: s.VMStatus,
		Protected: s.Protected, Ready: s.Ready, Hint: s.Hint, State: s.State,
		PortForwarding: backendSelection{Backend: s.ForwardingBackend},
		ReverseTunnels: tunnelStatusFile{Healthy: true, Forwards: orEmpty(s.Forwards)},
		NativeForwards: nativeStatusFile{Healthy: true, Forwards: orEmpty(s.NativeForwards)},
	}
	for _, t := range s.Forwards {
		f.ReverseTunnels.Healthy = f.ReverseTunnels.Healthy && t.Listening
	}
	for _, n := range s.NativeForwards {
		f.NativeForwards.Healthy = f.NativeForwards.Healthy && n.ready()
	}
	f.Lima.Drift = orEmpty(s.Drift)
	f.Lima.Mounts = pair(desired.Mounts, current.Mounts)
	f.Lima.PortForwards = pair(desired.PortForwards, current.PortForwards)
	f.Lima.SSH.ForwardAgent = agentStatusFile{Desired: desired.SSH.ForwardAgent, Current: current.SSH.ForwardAgent, Available: s.AgentAvailable}
	f.Lima.MountInotify = pair(desired.MountInotify, current.MountInotify)
	f.Lima.NetworkOpts.HostLoopback = pair(desired.NetworkOpts.HostLoopback, current.NetworkOpts.HostLoopback)
	f.Lima.Containerd = pair(desired.Containerd, current.Containerd)
	return f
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
	Forwards []Forward `json:"forwards"`
}

func (p Plan) file() planFile {
	return planFile{
		OutputVersion: outputVersion,
		Instance:      p.Instance, Status: p.VMStatus,
		Current: currentPlan{
			Project:        p.CurrentProject,
			PortForwarding: backendSelection{Backend: p.CurrentBackend},
			Lima:           p.Current.listed(),
		},
		Desired: desiredPlan{
			Project:        p.Project,
			PortForwarding: backendSelection{Backend: p.ForwardingBackend},
			ReverseTunnels: tunnelPlanFile{Forwards: orEmpty(p.Forwards)},
			Lima:           p.Desired.listed(),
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
