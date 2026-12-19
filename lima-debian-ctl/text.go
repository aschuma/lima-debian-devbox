package main

import (
	"fmt"
	"slices"
	"strings"
)

// Human-readable summaries of plan, status and activation. status.go holds
// the machine-readable documents.

// line is one value of a row. mark is ' ' (plain), '-' (old) or '+' (new).
type line struct {
	mark byte
	text string
}

// textRows collects labelled rows; further lines of a row continue under the
// value column. The marks are always printed, colour only when asked for.
type textRows struct {
	b     strings.Builder
	color bool
}

func (t *textRows) add(label string, lines ...line) {
	for _, l := range lines {
		value := l.text
		if l.mark != ' ' {
			value = fmt.Sprintf("%c %s", l.mark, l.text)
		}
		switch {
		case t.color && l.mark == '-':
			value = "\x1b[90m" + value + "\x1b[0m"
		case t.color && l.mark == '+':
			value = "\x1b[1m" + value + "\x1b[0m"
		}
		fmt.Fprintf(&t.b, "  %-12s%s\n", label, value)
		label = ""
	}
}

func (t *textRows) row(label, text string) { t.add(label, line{' ', text}) }

func (t *textRows) section(title string) { fmt.Fprintf(&t.b, "\n%s\n", title) }

// check marks an observation as healthy (ok), failed (FAIL) or disabled/not
// inspected (--) in text rather than colour; an empty mark continues the
// previous row. It does not compute readiness.
func (t *textRows) check(mark, label, value string) {
	if mark != "" {
		mark = "[" + mark + "]"
	}
	fmt.Fprintf(&t.b, "  %-6s %-12s%s\n", mark, label, value)
}

func either(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

func okMark(ok bool) string  { return either(ok, "ok", "FAIL") }
func enabled(on bool) string { return either(on, "enabled", "disabled") }

// diffValue shows a changed value as its old and new line; an empty side has
// no line. An unchanged value has no lines at all.
func diffValue(current, desired string) []line {
	var lines []line
	if current != desired && current != "" {
		lines = append(lines, line{'-', current})
	}
	if current != desired && desired != "" {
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
// keeping the longest common subsequence as unchanged.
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

// diffLines describes the removed and added items of a list.
func diffLines[T any](current, desired []T, equal func(current, desired T) bool, describe func(T) string) []line {
	var lines []line
	for _, op := range diffList(current, desired, equal) {
		switch op.mark {
		case '-':
			lines = append(lines, line{'-', describe(current[op.current])})
		case '+':
			lines = append(lines, line{'+', describe(desired[op.desired])})
		}
	}
	return lines
}

func (m Mount) describe() string {
	return fmt.Sprintf("%s <- %s (%s)", m.Guest, m.Host, either(m.Writable, "rw", "ro"))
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

// describe shows a reverse SSH tunnel with its listener side first.
func (f Forward) describe() string {
	return fmt.Sprintf("ssh   guest:%d -> host %s:%d", f.GuestPort, f.TargetHost, f.HostPort)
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

// portPolicy says what happens to guest ports no rule names.
func portPolicy(rules []portForward) string {
	i := slices.IndexFunc(rules, portForward.isIgnoreAll)
	switch {
	case i < 0:
		return "automatic forwarding allowed"
	case i < len(rules)-1:
		return "catch-all blocks later rules"
	}
	return "undeclared ports disabled"
}

// configurationChanges lists only the settings activation would change,
// including drift from the fixed baseline or the automatic-forwarding policy.
func configurationChanges(current, desired limaSettings, color bool) string {
	// The catch-all rule is reported as the port policy, not as a local port.
	declared := func(rules []portForward) []portForward {
		return slices.DeleteFunc(slices.Clone(rules), portForward.isIgnoreAll)
	}
	t := textRows{color: color}
	t.add("Mounts", diffLines(current.Mounts, desired.Mounts, func(c, d Mount) bool { return c == d }, Mount.describe)...)
	t.add("Local ports", diffLines(declared(current.PortForwards), declared(desired.PortForwards), forwardRulesEqual, portForward.describe)...)
	t.add("Port policy", diffValue(portPolicy(current.PortForwards), portPolicy(desired.PortForwards))...)
	t.add("SSH agent", diffValue(enabled(current.SSH.ForwardAgent), enabled(desired.SSH.ForwardAgent))...)
	t.add("Inotify", diffValue(enabled(current.MountInotify), enabled(desired.MountInotify))...)
	t.add("Loopback", diffValue(enabled(current.NetworkOpts.HostLoopback), enabled(desired.NetworkOpts.HostLoopback))...)
	t.add("Containerd", diffValue(current.Containerd.describe(), desired.Containerd.describe())...)
	return t.b.String()
}

func (t *textRows) changes(current, desired limaSettings) {
	if changes := configurationChanges(current, desired, t.color); changes != "" {
		t.section("Configuration changes")
		t.b.WriteString(changes)
	}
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

// text shows what activation would do, the settings it would change and the
// forwarding the project asks for. Reverse tunnels are listed without a diff:
// the instance's current tunnels are not recorded.
func (p Plan) text(color bool) string {
	t := textRows{color: color}
	fmt.Fprintf(&t.b, "[plan] %s → %s\n", p.Project, p.Instance)
	t.section("Changes")
	if p.CurrentProject != p.Project {
		previous := p.CurrentProject
		if previous == "" {
			previous = "(none)"
		}
		t.row("Project", previous+" → "+p.Project)
	}
	if actions := p.actions(); len(actions) > 0 {
		t.row("VM", strings.Join(actions, ", "))
	}
	for _, reason := range p.Reasons {
		// Drift is shown in full under "Configuration changes".
		if !strings.HasPrefix(reason, limaDriftReason) {
			t.row("Reason", reason)
		}
	}
	if !p.pending() {
		t.row("Actions", "none")
	}
	t.changes(p.Current, p.Desired)
	t.section("Forwarding")
	t.row("Local", nativeSummary(len(p.NativeForwards)))
	for _, rule := range p.NativeForwards {
		t.row("", rule.describe())
	}
	reverse := "disabled"
	if len(p.Forwards) > 0 {
		ports := make([]string, len(p.Forwards))
		for i, f := range p.Forwards {
			ports[i] = fmt.Sprint(f.GuestPort)
		}
		reverse = "guest → host: " + strings.Join(ports, ", ")
	}
	t.row("Reverse", reverse)
	for _, f := range p.Forwards {
		if f.GuestPort != f.HostPort || f.TargetHost != "127.0.0.1" {
			t.row("", f.describe())
		}
	}
	t.row("SSH agent", enabled(p.Desired.SSH.ForwardAgent))
	if p.ConfirmationRequired {
		t.b.WriteString("\nApproval required before changing the VM.\n")
	}
	return t.b.String()
}

func nativeSummary(count int) string {
	switch count {
	case 0:
		return "disabled"
	case 1:
		return "1 native rule"
	}
	return fmt.Sprintf("%d native rules", count)
}

// nativeCheckMark summarises the native rules: any failure wins, then any
// rule that was not inspected.
func nativeCheckMark(rules []NativeForwardStatus) string {
	mark := "ok"
	if len(rules) == 0 {
		mark = "--"
	}
	for _, rule := range rules {
		switch {
		case rule.State == notInspected && rule.Configured:
			mark = "--"
		case !rule.ready():
			return "FAIL"
		}
	}
	return mark
}

// text leads with readiness, then problems and any configuration diff.
func (s Status) text(color bool) string {
	t := textRows{color: color}
	fmt.Fprintf(&t.b, "[status] %s → %s\n\n", s.SelectedProject, s.Instance)
	if s.VMStatus != statusRunning {
		s.inactiveText(&t)
		return t.b.String()
	}
	var problems []string
	problem := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if s.Hint != "" {
		problem("%s", s.Hint)
	}
	if s.State.Project != "" && s.State.Project != s.SelectedProject {
		problem("Recorded project: %s", s.State.Project)
	}
	if s.State.Project != "" && s.State.Phase != PhaseReady {
		problem("Activation phase: %s", s.State.Phase)
	}
	listening := 0
	for _, f := range s.Forwards {
		if f.Listening {
			listening++
		} else {
			problem("Guest port %d: reverse tunnel is not listening", f.GuestPort)
		}
	}
	for _, rule := range s.NativeForwards {
		switch {
		case !rule.Configured:
			problem("Guest port %s: native rule is not configured", portRange(rule.GuestPort, rule.GuestPortRange))
		case !rule.ready():
			problem("Guest port %s: native rule %s", portRange(rule.GuestPort, rule.GuestPortRange), rule.State)
		}
	}
	agentWanted := s.Desired.SSH.ForwardAgent
	agentOK := s.Current.SSH.ForwardAgent && s.AgentAvailable
	if agentWanted && !agentOK {
		problem("Requested SSH agent is unavailable in the guest")
	}
	if !s.Ready && len(problems) == 0 {
		problem("Project is not ready")
	}

	t.check(okMark(s.Ready), "Ready", either(s.Ready, "yes", "no"))
	t.check("ok", "VM", s.VMStatus)
	mountsMatch := slices.Equal(s.Current.Mounts, s.Desired.Mounts)
	t.check(okMark(mountsMatch), "Mounts", either(mountsMatch, "configuration matches", "configuration differs"))
	t.check(nativeCheckMark(s.NativeForwards), "Local", nativeSummary(len(s.NativeForwards)))
	for _, rule := range s.NativeForwards {
		t.check("", "", rule.portForward.describe()+"  "+string(rule.State))
	}
	if len(s.Forwards) == 0 {
		t.check("--", "Reverse", "disabled")
	} else {
		t.check(okMark(listening == len(s.Forwards)), "Reverse", fmt.Sprintf("%d/%d listening", listening, len(s.Forwards)))
	}
	if !agentWanted {
		t.check("--", "SSH agent", "disabled")
	} else {
		t.check(okMark(agentOK), "SSH agent", either(agentOK, "available", "unavailable"))
	}
	if len(problems) > 0 {
		t.section("Needs attention")
		for _, text := range problems {
			fmt.Fprintf(&t.b, "  [FAIL] %s\n", text)
		}
	}
	t.changes(s.Current, s.Desired)
	if len(problems) > 0 {
		t.b.WriteString("\nNext: lima-debian-ctl activate\n")
	}
	return t.b.String()
}

// inactiveText reports configuration only: a VM that is not running has no
// live listeners to observe, and proposed changes belong to plan.
func (s Status) inactiveText(t *textRows) {
	configured := func(count int) string {
		if count == 0 {
			return "disabled"
		}
		return fmt.Sprintf("%d configured; not inspected", count)
	}
	t.check("--", "Ready", "no")
	t.check("--", "VM", s.VMStatus)
	t.check("--", "Mounts", fmt.Sprintf("%d in project config", len(s.Desired.Mounts)))
	t.check("--", "Local", configured(len(s.NativeForwards)))
	for _, rule := range s.NativeForwards {
		t.check("", "", rule.portForward.describe())
	}
	t.check("--", "Reverse", configured(len(s.Forwards)))
	agent := "disabled"
	if s.Desired.SSH.ForwardAgent {
		agent = "enabled; not inspected"
	}
	t.check("--", "SSH agent", agent)
	if s.State.Project != "" && s.State.Phase != PhaseReady {
		t.check("--", "Last phase", string(s.State.Phase))
	}
	t.b.WriteString("\nNext: lima-debian-ctl activate\n")
}

// activationText reports only what activation's own checks establish; it does
// not claim application health or verified runtime mounts.
func activationText(c Config) string {
	return fmt.Sprintf("✓ %s activated on %s — run 'lima-debian-ctl shell'.\n", c.Project, c.Instance)
}
