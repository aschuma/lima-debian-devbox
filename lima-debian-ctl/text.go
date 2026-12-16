package main

import (
	"fmt"
	"strings"
)

// This file holds the text form of plan and status, printed by default and
// before the activation prompt. It reads like a diff from what the instance
// has to what the project wants: unchanged values are plain lines, "-" lines
// (red) are what activation removes and "+" lines (green) what it adds. The
// full documents, with both sides as data, are in status.go.

// line is one value of a row. mark is ' ' (unchanged), '-' or '+'.
type line struct {
	mark byte
	text string
}

func plain(texts ...string) []line {
	lines := make([]line, 0, len(texts))
	for _, text := range texts {
		lines = append(lines, line{' ', text})
	}
	return lines
}

// textRows collects labelled rows; further lines of a row continue under the
// value column. The marks are always printed, colour only when asked for.
type textRows struct {
	b     strings.Builder
	color bool
}

func (t *textRows) add(label string, lines ...line) {
	for _, l := range lines {
		value := fmt.Sprintf("%c %s", l.mark, l.text)
		switch {
		case t.color && l.mark == '-':
			value = "\x1b[31m" + value + "\x1b[0m"
		case t.color && l.mark == '+':
			value = "\x1b[32m" + value + "\x1b[0m"
		}
		fmt.Fprintf(&t.b, "%-11s%s\n", label, value)
		label = ""
	}
}

// diffValue compares one value. An empty side has no line: a value that is
// only desired is an addition.
func diffValue(current, desired string) []line {
	if current == desired {
		return plain(desired)
	}
	var lines []line
	if current != "" {
		lines = append(lines, line{'-', current})
	}
	if desired != "" {
		lines = append(lines, line{'+', desired})
	}
	return lines
}

// diffOp is one step from the current list to the desired one, with the
// index of the item on each side (-1 where it has none).
type diffOp struct {
	mark             byte
	current, desired int
}

// diffList turns current into desired with the fewest removals and additions,
// keeping the longest common subsequence as unchanged. The lists are equal
// exactly when no step has a mark, which is how drift compares them.
func diffList[T any](current, desired []T, equal func(current, desired T) bool) []diffOp {
	// common[i][j] is the length of the longest common subsequence of
	// current[i:] and desired[j:].
	common := make([][]int, len(current)+1)
	for i := range common {
		common[i] = make([]int, len(desired)+1)
	}
	for i := len(current) - 1; i >= 0; i-- {
		for j := len(desired) - 1; j >= 0; j-- {
			if equal(current[i], desired[j]) {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	ops := make([]diffOp, 0, len(current)+len(desired))
	i, j := 0, 0
	for i < len(current) || j < len(desired) {
		switch {
		case i < len(current) && j < len(desired) && equal(current[i], desired[j]):
			ops = append(ops, diffOp{' ', i, j})
			i, j = i+1, j+1
		case i < len(current) && (j == len(desired) || common[i+1][j] >= common[i][j+1]):
			ops = append(ops, diffOp{'-', i, -1})
			i++
		default:
			ops = append(ops, diffOp{'+', -1, j})
			j++
		}
	}
	return ops
}

func (m Mount) describe() string {
	mode := "ro"
	if m.Writable {
		mode = "rw"
	}
	return fmt.Sprintf("%s <- %s (%s)", m.Guest, m.Host, mode)
}

func diffMounts(current, desired []Mount) []line {
	var lines []line
	for _, op := range diffList(current, desired, func(c, d Mount) bool { return c == d }) {
		if op.mark == '-' {
			lines = append(lines, line{'-', current[op.current].describe()})
		} else {
			lines = append(lines, line{op.mark, desired[op.desired].describe()})
		}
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

// describe shows a Lima rule on one line, for example
// "lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000". Rules the
// controller never writes itself are shown in Lima's own fields.
func (p portForward) describe() string {
	switch {
	case p.isIgnoreAll():
		return "lima  ignore all other guest ports"
	case p.Ignore || p.Reverse || p.GuestSocket != "" || p.HostSocket != "":
		return "lima  " + jsonString(p)
	}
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

// diffRules compares the instance's rule list with the project's. note adds
// a remark, such as the forwarding state, to rule i of the desired list when
// the instance has it.
func diffRules(current, desired []portForward, note func(i int) string) []line {
	var lines []line
	for _, op := range diffList(current, desired, forwardRulesEqual) {
		switch op.mark {
		case '-':
			lines = append(lines, line{'-', current[op.current].describe()})
		case '+':
			lines = append(lines, line{'+', desired[op.desired].describe()})
		default:
			lines = append(lines, withNote(line{' ', desired[op.desired].describe()}, note(op.desired)))
		}
	}
	return lines
}

// noteSeparator divides a line from its remark until alignNotes pads it.
const noteSeparator = "\x00"

func withNote(l line, note string) line {
	if note != "" {
		l.text += noteSeparator + note
	}
	return l
}

// alignNotes puts the remarks of the lines into one column.
func alignNotes(lines []line) []line {
	width := 0
	for _, l := range lines {
		if text, _, noted := strings.Cut(l.text, noteSeparator); noted {
			width = max(width, len(text))
		}
	}
	for i, l := range lines {
		if text, note, noted := strings.Cut(l.text, noteSeparator); noted {
			lines[i].text = fmt.Sprintf("%-*s  %s", width, text, note)
		}
	}
	return lines
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (c instanceContainerd) describe() string {
	switch {
	case c.System && c.User:
		return "system and user on"
	case c.System:
		return "system on"
	case c.User:
		return "user on"
	}
	return "off"
}

// addSettings adds the rows every plan and status share: the forwarding
// backend and the managed Lima settings, each as a diff from current to
// desired. forwards are the lines of the Forwards row.
func (t *textRows) addSettings(currentBackend, backend Backend, current, desired limaSettings, forwards []line, agent []line) {
	t.add("Ports", diffValue(string(currentBackend), string(backend))...)
	t.add("Mounts", diffMounts(current.Mounts, desired.Mounts)...)
	t.add("Forwards", alignNotes(forwards)...)
	t.add("SSH agent", agent...)
	t.add("Inotify", diffValue(onOff(current.MountInotify), onOff(desired.MountInotify))...)
	t.add("Loopback", diffValue(onOff(current.NetworkOpts.HostLoopback), onOff(desired.NetworkOpts.HostLoopback))...)
	t.add("Containerd", diffValue(current.Containerd.describe(), desired.Containerd.describe())...)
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

// text shows what activation would do, then the diff it would apply. Custom
// tunnels are plain lines: the instance's current tunnels are not recorded.
func (p Plan) text(color bool) string {
	t := textRows{color: color}
	doc := p.file()
	t.add("Project", diffValue(p.CurrentProject, p.Project)...)
	t.add("VM", plain(fmt.Sprintf("%s (%s)", p.Instance, p.VMStatus))...)
	if actions := p.actions(); len(actions) > 0 {
		t.add("Actions", plain(strings.Join(actions, ", "))...)
	} else {
		t.add("Actions", plain("none")...)
	}
	var reasons []string
	for _, reason := range p.Reasons {
		// The diff below shows which Lima settings differ.
		if !strings.HasPrefix(reason, limaDriftReason) {
			reasons = append(reasons, reason)
		}
	}
	t.add("Reasons", plain(reasons...)...)
	forwards := diffRules(doc.Current.Lima.PortForwards, doc.Desired.Lima.PortForwards, func(int) string { return "" })
	for _, f := range p.Forwards {
		forwards = append(forwards, line{' ', f.describe()})
	}
	agent := diffValue(onOff(doc.Current.Lima.SSH.ForwardAgent), onOff(doc.Desired.Lima.SSH.ForwardAgent))
	t.addSettings(p.CurrentBackend, p.ForwardingBackend, doc.Current.Lima, doc.Desired.Lima, forwards, agent)
	return t.b.String()
}

// text shows readiness, then the same rows as the plan: plain where the
// instance has what the project wants, a diff where it has drifted. Forwards
// carry their state.
func (s Status) text(color bool) string {
	t := textRows{color: color}
	t.add("Project", diffValue(s.State.Project, s.SelectedProject)...)
	vm := s.VMStatus
	if s.Protected {
		vm += ", protected"
	}
	t.add("VM", plain(fmt.Sprintf("%s (%s)", s.Instance, vm))...)
	if s.Ready {
		t.add("Ready", plain("yes")...)
	} else {
		t.add("Ready", plain("no")...)
	}
	if s.Hint != "" {
		t.add("Hint", plain(s.Hint)...)
	}
	if s.State.Project != "" && s.State.Phase != PhaseReady {
		t.add("Phase", plain(string(s.State.Phase))...)
	}

	current := newLimaSettings(s.CurrentMounts, s.CurrentPolicy, s.SSHAgent.Current, s.MountInotify.Current, s.HostLoopback.Current, s.Containerd)
	desired := newLimaSettings(s.Mounts, s.NativePolicy, s.SSHAgent.Desired, s.MountInotify.Desired, s.HostLoopback.Desired, instanceContainerd{})
	// The project's rules lead the desired list, so rule i has the state of
	// native forward i.
	forwards := diffRules(current.PortForwards, desired.PortForwards, func(i int) string {
		if i >= len(s.NativeForwards) {
			return ""
		}
		return string(s.NativeForwards[i].State)
	})
	for _, f := range s.Forwards {
		state := "not listening"
		if f.Listening {
			state = "listening"
		}
		forwards = append(forwards, withNote(line{' ', f.describe()}, state))
	}
	agent := diffValue(onOff(s.SSHAgent.Current), onOff(s.SSHAgent.Desired))
	if s.SSHAgent.Current && s.SSHAgent.Desired {
		agent = plain(s.SSHAgent.describe(s.VMStatus == statusRunning))
	}
	t.addSettings(s.State.PortForwarding.Backend, s.ForwardingBackend, current, desired, forwards, agent)
	return t.b.String()
}

// describe says whether an agent that is on everywhere reaches the guest.
func (a SSHAgentStatus) describe(running bool) string {
	switch {
	case a.Available:
		return "forwarded"
	case running:
		return "on, but the socket is missing in the guest"
	}
	return "on"
}
