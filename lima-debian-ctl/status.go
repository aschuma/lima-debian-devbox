package main

// This file holds the user-facing JSON documents of status and plan. Like
// projectFile for the configuration, they are wire formats separate from the
// internal Status and Plan values. Their shape mirrors .devvm.yaml
// (portForwarding, localTunnels, reverseTunnels, lima.*), keys are camelCase,
// and Lima's own field names are used wherever Lima has them: the instance
// status/protected flags of `limactl list --json`, and the lima.yaml keys
// mounts, ssh.forwardAgent, mountInotify, networkOpts.hostLoopback, containerd
// and portForwards. State is emitted in its single JSON form (see state.go).

type statusFile struct {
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

type limaStatus struct {
	SSH struct {
		ForwardAgent agentStatusFile `json:"forwardAgent"`
	} `json:"ssh"`
	MountInotify settingStatusFile `json:"mountInotify"`
	NetworkOpts  struct {
		HostLoopback settingStatusFile `json:"hostLoopback"`
	} `json:"networkOpts"`
	// Containerd reports the instance's actual values in Lima's format. It is
	// not a project setting: the controller always wants both switches off,
	// so any true value is drift.
	Containerd   instanceContainerd  `json:"containerd"`
	PortForwards []nativeForwardFile `json:"portForwards"`
}

// settingStatusFile compares the configured value with the instance's value.
type settingStatusFile struct {
	Wanted  bool `json:"wanted"`
	Enabled bool `json:"enabled"`
}

type agentStatusFile struct {
	Wanted    bool `json:"wanted"`
	Enabled   bool `json:"enabled"`
	Available bool `json:"available"`
}

// nativeForwardFile is a lima.portForwards rule in Lima's field names plus
// its observed forwarding state.
type nativeForwardFile struct {
	portForward
	Configured     bool         `json:"configured"`
	Listening      bool         `json:"listening"`
	State          forwardState `json:"state"`
	GuestListeners []string     `json:"guestListeners"`
}

func (s Status) file() statusFile {
	f := statusFile{
		Project: s.SelectedProject, Instance: s.Instance, Status: s.VMStatus,
		Protected: s.Protected, Ready: s.Ready, Hint: s.Hint, State: s.State,
		PortForwarding: backendSelection{Backend: s.ForwardingBackend},
		LocalTunnels:   s.tunnelFile(HostToGuest),
		ReverseTunnels: s.tunnelFile(GuestToHost),
	}
	f.Lima.SSH.ForwardAgent = agentStatusFile(s.SSHAgent)
	f.Lima.MountInotify = settingStatusFile(s.MountInotify)
	f.Lima.NetworkOpts.HostLoopback = settingStatusFile(s.HostLoopback)
	f.Lima.Containerd = s.Containerd
	f.Lima.PortForwards = make([]nativeForwardFile, 0, len(s.NativeForwards))
	for _, n := range s.NativeForwards {
		f.Lima.PortForwards = append(f.Lima.PortForwards, nativeForwardFile(n))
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

// planFile is the plan document: the desired configuration in the
// .devvm.yaml shape, plus what activation would change.
type planFile struct {
	Project              string           `json:"project"`
	Instance             string           `json:"instance"`
	Status               string           `json:"status"`
	Restart              bool             `json:"restart"`
	Edit                 bool             `json:"edit"`
	Takeover             bool             `json:"takeover"`
	ConfirmationRequired bool             `json:"confirmationRequired"`
	Reasons              []string         `json:"reasons"`
	PortForwarding       backendSelection `json:"portForwarding"`
	LocalTunnels         tunnelPlanFile   `json:"localTunnels"`
	ReverseTunnels       tunnelPlanFile   `json:"reverseTunnels"`
	Lima                 limaPlan         `json:"lima"`
	Previous             previousPlan     `json:"previous"`
}

type tunnelPlanFile struct {
	Forwards []tunnelFile `json:"forwards"`
}

// limaPlan is what activation writes to the instance. PortForwards are the
// project's native rules; Policy is the complete generated rule list,
// including the catch-all ignore rule.
type limaPlan struct {
	Mounts       []Mount       `json:"mounts"`
	PortForwards []portForward `json:"portForwards"`
	Policy       []portForward `json:"portForwardPolicy"`
}

// previousPlan is what activation replaces.
type previousPlan struct {
	Project string `json:"project,omitempty"`
	Lima    struct {
		Mounts []Mount `json:"mounts"`
	} `json:"lima"`
}

func (p Plan) file() planFile {
	f := planFile{
		Project: p.Project, Instance: p.Instance, Status: p.VMStatus,
		Restart: p.Restart, Edit: p.Edit, Takeover: p.Takeover,
		ConfirmationRequired: p.ConfirmationRequired, Reasons: orEmpty(p.Reasons),
		PortForwarding: backendSelection{Backend: p.ForwardingBackend},
		LocalTunnels:   tunnelPlanFile{Forwards: tunnelFiles(p.Forwards, HostToGuest)},
		ReverseTunnels: tunnelPlanFile{Forwards: tunnelFiles(p.Forwards, GuestToHost)},
		Lima:           limaPlan{Mounts: orEmpty(p.Mounts), PortForwards: orEmpty(p.NativeForwards), Policy: orEmpty(p.NativePolicy)},
	}
	f.Previous.Project = p.PreviousProject
	f.Previous.Lima.Mounts = orEmpty(p.PreviousMounts)
	return f
}

// orEmpty keeps JSON lists as [] rather than null.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}
