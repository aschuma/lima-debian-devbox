package main

import (
	"fmt"
	"strings"
)

// This file holds the short text form of plan and status, printed by default
// and before the activation prompt. The full documents are in status.go.

// textRows collects "label value" lines; further values of a label continue
// under the value column.
type textRows struct{ b strings.Builder }

func (t *textRows) add(label string, values ...string) {
	for _, v := range values {
		fmt.Fprintf(&t.b, "%-9s %s\n", label, v)
		label = ""
	}
}

func (m Mount) describe() string {
	mode := "ro"
	if m.Writable {
		mode = "rw"
	}
	return fmt.Sprintf("%s <- %s (%s)", m.Guest, m.Host, mode)
}

// mountLines lists the desired mounts, or what replaces what when the
// instance has other mounts.
func mountLines(desired, current []Mount) []string {
	lines := make([]string, 0, len(desired)+len(current))
	if mountsEqual(current, desired) {
		for _, m := range desired {
			lines = append(lines, m.describe())
		}
		return lines
	}
	for _, m := range current {
		lines = append(lines, "- "+m.describe())
	}
	for _, m := range desired {
		lines = append(lines, "+ "+m.describe())
	}
	return lines
}

func portRange(port int, ports []int) string {
	if len(ports) == 2 && ports[0] != ports[1] {
		return fmt.Sprintf("%d-%d", ports[0], ports[1])
	}
	if len(ports) == 2 {
		port = ports[0]
	}
	return fmt.Sprint(port)
}

// describe shows a native rule, for example
// "lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000".
func (p portForward) describe() string {
	text := fmt.Sprintf("lima  %s host %s:%s -> guest %s:%s", p.Proto,
		p.HostIP, portRange(p.HostPort, p.HostPortRange), p.GuestIP, portRange(p.GuestPort, p.GuestPortRange))
	if p.Static {
		text += " (static)"
	}
	return text
}

// describe shows a custom SSH tunnel with its listener side first.
func (f Forward) describe() string {
	if f.Direction == GuestToHost {
		return fmt.Sprintf("ssh   guest:%d -> host %s:%d", f.ListenPort, f.TargetHost, f.TargetPort)
	}
	return fmt.Sprintf("ssh   host:%d -> guest %s:%d", f.ListenPort, f.TargetHost, f.TargetPort)
}

// actions lists what activation would do to the VM, in order.
func (p Plan) actions() []string {
	var actions []string
	if p.Takeover {
		actions = append(actions, "take over the VM")
	}
	if p.Edit {
		actions = append(actions, "edit the Lima configuration")
	}
	switch {
	case p.Restart:
		actions = append(actions, "restart the VM")
	case p.VMStatus != statusRunning:
		actions = append(actions, "start the VM")
	}
	return actions
}

// pending reports whether activation has work to do: a VM to start, restart,
// edit or take over, or a project to switch or complete. It says nothing about
// credentials or tunnel health; status reports those.
func (p Plan) pending() bool {
	return len(p.actions()) > 0 || len(p.Reasons) > 0
}

func (p Plan) text() string {
	var t textRows
	project := p.Project
	switch {
	case p.CurrentProject == "":
		project += " (no project recorded for this VM)"
	case p.CurrentProject != p.Project:
		project = p.CurrentProject + " -> " + p.Project
	}
	t.add("Project", project)
	t.add("VM", fmt.Sprintf("%s (%s)", p.Instance, p.VMStatus))
	if actions := p.actions(); len(actions) > 0 {
		t.add("Actions", strings.Join(actions, ", "))
	} else {
		t.add("Actions", "none")
	}
	t.add("Reasons", p.Reasons...)
	t.add("Mounts", mountLines(p.Mounts, p.CurrentConfig.Mounts)...)
	t.add("Ports", string(p.ForwardingBackend))
	var forwards []string
	for _, rule := range p.NativeForwards {
		forwards = append(forwards, rule.describe())
	}
	for _, f := range p.Forwards {
		forwards = append(forwards, f.describe())
	}
	t.add("Forwards", forwards...)
	return t.b.String()
}

func (s Status) text() string {
	var t textRows
	t.add("Project", s.SelectedProject)
	vm := s.VMStatus
	if s.Protected {
		vm += ", protected"
	}
	t.add("VM", fmt.Sprintf("%s (%s)", s.Instance, vm))
	if s.Ready {
		t.add("Ready", "yes")
	} else {
		t.add("Ready", "no")
	}
	if s.Hint != "" {
		t.add("Hint", s.Hint)
	}
	switch {
	case s.State.Project == "":
		t.add("Active", "no project recorded for this VM")
	case s.State.Project != s.SelectedProject:
		t.add("Active", fmt.Sprintf("%s (%s)", s.State.Project, s.State.Phase))
	case s.State.Phase != PhaseReady:
		t.add("Phase", string(s.State.Phase))
	}
	t.add("Mounts", mountLines(s.Mounts, s.CurrentMounts)...)
	t.add("Ports", string(s.ForwardingBackend))

	// Forwards with their state in an aligned second column.
	var forwards, states []string
	for _, n := range s.NativeForwards {
		state := string(n.State)
		if !n.Configured {
			state = "not configured"
		}
		forwards, states = append(forwards, n.describe()), append(states, state)
	}
	for _, f := range s.Forwards {
		state := "not listening"
		if f.Listening {
			state = "listening"
		}
		forwards, states = append(forwards, f.describe()), append(states, state)
	}
	width := 0
	for _, f := range forwards {
		width = max(width, len(f))
	}
	for i, f := range forwards {
		forwards[i] = fmt.Sprintf("%-*s  %s", width, f, states[i])
	}
	t.add("Forwards", forwards...)

	t.add("SSH agent", s.SSHAgent.describe(s.VMStatus == statusRunning))
	if len(s.Drift) > 0 {
		t.add("Drift", "lima: "+strings.Join(s.Drift, ", "))
	}
	return t.b.String()
}

func (a SSHAgentStatus) describe(running bool) string {
	onOff := map[bool]string{true: "on", false: "off"}
	switch {
	case a.Desired != a.Current:
		return fmt.Sprintf("desired %s, currently %s", onOff[a.Desired], onOff[a.Current])
	case !a.Desired:
		return "off"
	case a.Available:
		return "forwarded"
	case running:
		return "on, but the socket is missing in the guest"
	}
	return "on"
}
