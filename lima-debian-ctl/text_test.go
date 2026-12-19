package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func testRule(hostPort, guestPort int) portForward {
	no := false
	return portForward{GuestIP: "127.0.0.1", GuestIPMustBeZero: &no, GuestPort: guestPort, GuestPortRange: []int{guestPort, guestPort},
		HostIP: "127.0.0.1", HostPort: hostPort, HostPortRange: []int{hostPort, hostPort}, Proto: "tcp"}
}

// testSettings are in-sync Lima settings with one mount, the catch-all rule,
// agent forwarding and host loopback.
func testSettings(rules ...portForward) limaSettings {
	s := limaSettings{Mounts: []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}, PortForwards: append(rules, ignoreAllForwards()...)}
	s.SSH.ForwardAgent, s.NetworkOpts.HostLoopback = true, true
	return s
}

func readyTextStatus() Status {
	return Status{Instance: "devbox", VMStatus: statusRunning, SelectedProject: "service-a", Ready: true,
		State: State{Project: "service-a", Phase: PhaseReady}, Current: testSettings(), Desired: testSettings(), AgentAvailable: true,
		Forwards: []ForwardStatus{{Forward: Forward{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}, Listening: true}}}
}

func TestStatusText(t *testing.T) {
	rule := testRule(8080, 3000)
	native := func(configured bool, state forwardState) func(*Status) {
		return func(s *Status) {
			s.Current, s.Desired = testSettings(rule), testSettings(rule)
			s.NativeForwards = []NativeForwardStatus{{portForward: rule, Configured: configured, State: state}}
			s.Ready = s.NativeForwards[0].ready()
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*Status)
		want   string
	}{
		{"ready", func(*Status) {}, `[status] service-a → devbox

  [ok]   Ready       yes
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [--]   Local       disabled
  [ok]   Reverse     1/1 listening
  [ok]   SSH agent   available
`},
		{"tunnel down", func(s *Status) {
			s.Ready, s.Forwards[0].Listening, s.Hint = false, false, "project tunnels are down; run activate"
		}, `[status] service-a → devbox

  [FAIL] Ready       no
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [--]   Local       disabled
  [FAIL] Reverse     0/1 listening
  [ok]   SSH agent   available

Needs attention
  [FAIL] project tunnels are down; run activate
  [FAIL] Guest port 1080: reverse tunnel is not listening

Next: lima-debian-ctl activate
`},
		// Agent availability is a diagnostic: it does not alter computed readiness.
		{"agent unavailable", func(s *Status) { s.AgentAvailable = false }, `[status] service-a → devbox

  [ok]   Ready       yes
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [--]   Local       disabled
  [ok]   Reverse     1/1 listening
  [FAIL] SSH agent   unavailable

Needs attention
  [FAIL] Requested SSH agent is unavailable in the guest

Next: lima-debian-ctl activate
`},
		// A dynamic rule without a guest service is waiting, not failing.
		{"native waiting", native(true, waitingForGuest), `[status] service-a → devbox

  [ok]   Ready       yes
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [ok]   Local       1 native rule
                     lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000  waiting for guest listener
  [ok]   Reverse     1/1 listening
  [ok]   SSH agent   available
`},
		{"native not forwarding", native(true, forwardingUnavailable), `[status] service-a → devbox

  [FAIL] Ready       no
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [FAIL] Local       1 native rule
                     lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000  forwarding not established
  [ok]   Reverse     1/1 listening
  [ok]   SSH agent   available

Needs attention
  [FAIL] Guest port 3000: native rule forwarding not established

Next: lima-debian-ctl activate
`},
		{"native not configured", native(false, notInspected), `[status] service-a → devbox

  [FAIL] Ready       no
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [FAIL] Local       1 native rule
                     lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000  not inspected
  [ok]   Reverse     1/1 listening
  [ok]   SSH agent   available

Needs attention
  [FAIL] Guest port 3000: native rule is not configured

Next: lima-debian-ctl activate
`},
		{"drift", func(s *Status) {
			s.Ready = false
			s.State.Project, s.State.Phase = "other", PhaseIncomplete
			s.Current.Mounts = []Mount{{Host: "/old", Guest: "/work/old"}}
			s.Current.Containerd.User = true
			s.Current.MountInotify = true
		}, `[status] service-a → devbox

  [FAIL] Ready       no
  [ok]   VM          Running
  [FAIL] Mounts      configuration differs
  [--]   Local       disabled
  [ok]   Reverse     1/1 listening
  [ok]   SSH agent   available

Needs attention
  [FAIL] Recorded project: other
  [FAIL] Activation phase: incomplete

Configuration changes
  Mounts      - /work/old <- /old (ro)
              + /work/a <- /src/a (rw)
  Inotify     - enabled
              + disabled
  Containerd  - user on
              + off

Next: lima-debian-ctl activate
`},
		// A stopped VM has configuration, not observations: nothing fails.
		{"stopped", func(s *Status) {
			native(true, notInspected)(s)
			s.VMStatus, s.Forwards[0].Listening = statusStopped, false
			s.Current.Mounts = nil
			s.State.Phase = PhaseStopped
		}, `[status] service-a → devbox

  [--]   Ready       no
  [--]   VM          Stopped
  [--]   Mounts      1 in project config
  [--]   Local       1 configured; not inspected
                     lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  [--]   Reverse     1 configured; not inspected
  [--]   SSH agent   enabled; not inspected
  [--]   Last phase  stopped

Next: lima-debian-ctl activate
`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := readyTextStatus()
			tt.change(&s)
			ready, document := s.Ready, jsonString(s.file())
			if got := s.text(false); got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
			if s.Ready != ready || jsonString(s.file()) != document {
				t.Error("rendering changed the status")
			}
		})
	}
}

func TestPlanText(t *testing.T) {
	rule := testRule(8080, 3000)
	for _, tt := range []struct {
		name   string
		change func(*Plan)
		want   string
	}{
		{"in sync", func(*Plan) {}, `[plan] service-a → devbox

Changes
  Actions     none

Forwarding
  Local       disabled
  Reverse     disabled
  SSH agent   enabled
`},
		{"stopped", func(p *Plan) { p.VMStatus = statusStopped }, `[plan] service-a → devbox

Changes
  VM          start the VM

Forwarding
  Local       disabled
  Reverse     disabled
  SSH agent   enabled
`},
		{"first activation", func(p *Plan) {
			p.CurrentProject, p.Takeover, p.Edit, p.Restart, p.ConfirmationRequired = "", true, true, true, true
			p.Reasons = []string{limaDriftReason + "mounts", "project switch or initial takeover"}
			p.Current = limaSettings{Mounts: []Mount{{Host: "/src/b", Guest: "/work/b"}, {Host: "/src/shared", Guest: "/work/shared"}}}
			p.Desired.Mounts = append(p.Desired.Mounts, Mount{Host: "/src/shared", Guest: "/work/shared"})
			p.Desired.PortForwards, p.NativeForwards = append([]portForward{rule}, p.Desired.PortForwards...), []portForward{rule}
			p.Forwards = []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}, {GuestPort: 15432, TargetHost: "registry.example", HostPort: 5432}}
		}, `[plan] service-a → devbox

Changes
  Project     (none) → service-a
  VM          take over the VM, edit the Lima configuration, restart the VM
  Reason      project switch or initial takeover

Configuration changes
  Mounts      - /work/b <- /src/b (ro)
              + /work/a <- /src/a (rw)
  Local ports + lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  Port policy - automatic forwarding allowed
              + undeclared ports disabled
  SSH agent   - disabled
              + enabled
  Loopback    - disabled
              + enabled

Forwarding
  Local       1 native rule
              lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  Reverse     guest → host: 1080, 15432
              ssh   guest:15432 -> host registry.example:5432
  SSH agent   enabled

Approval required before changing the VM.
`},
		// Lima applies the first matching rule: a catch-all placed first is drift.
		{"shadowed rule", func(p *Plan) {
			p.Edit, p.NativeForwards = true, []portForward{rule}
			p.Current.PortForwards = append(ignoreAllForwards(), rule)
			p.Desired.PortForwards = append([]portForward{rule}, ignoreAllForwards()...)
		}, `[plan] service-a → devbox

Changes
  VM          edit the Lima configuration

Configuration changes
  Port policy - catch-all blocks later rules
              + undeclared ports disabled

Forwarding
  Local       1 native rule
              lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  Reverse     disabled
  SSH agent   enabled
`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := Plan{Project: "service-a", CurrentProject: "service-a", Instance: "devbox", VMStatus: statusRunning, Current: testSettings(), Desired: testSettings()}
			tt.change(&p)
			document := jsonString(p.file())
			got := p.text(false)
			if got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
			if p.pending() == strings.Contains(got, "Actions     none") {
				t.Error("pending disagrees with the listed actions")
			}
			// Colour only wraps old values in gray and new values in bold.
			colored := p.text(true)
			if strings.Contains(got, "Configuration changes") != (strings.Contains(colored, "\x1b[90m- ") && strings.Contains(colored, "\x1b[1m+ ")) {
				t.Errorf("unexpected colour: %q", colored)
			}
			if strings.NewReplacer("\x1b[90m", "", "\x1b[1m", "", "\x1b[0m", "").Replace(colored) != got || jsonString(p.file()) != document {
				t.Error("colour changed the text or rendering changed the plan")
			}
		})
	}
}

// A stopped VM reports configuration: no listener failures and no proposed
// changes, which stay in the plan.
func TestStoppedStatusLeavesChangesToPlan(t *testing.T) {
	a, c, f := nativeController(t)
	f.inst.Status = statusStopped
	f.inst.Config.Mounts = []Mount{{Host: "/old", Guest: "/work/old"}}
	c.Forwards = []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}}
	s, err := a.Status(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	want := `[status] project-a → devbox

  [--]   Ready       no
  [--]   VM          Stopped
  [--]   Mounts      1 in project config
  [--]   Local       1 configured; not inspected
                     lima  any host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  [--]   Reverse     1 configured; not inspected
  [--]   SSH agent   enabled; not inspected

Next: lima-debian-ctl activate
`
	if got := s.text(false); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// The document lists the configured forwards too; uninspected is not healthy.
	doc := s.file()
	if s.Ready || len(doc.NativeForwards.Forwards) != 1 || doc.NativeForwards.Healthy || len(doc.ReverseTunnels.Forwards) != 1 || doc.ReverseTunnels.Healthy {
		t.Fatalf("stopped status document: %s", jsonString(doc))
	}
	rec, err := a.plan(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if plan := rec.Plan.text(false); !strings.Contains(plan, "Configuration changes") || !strings.Contains(plan, "- /work/old") {
		t.Fatalf("plan lost the stopped instance's diff:\n%s", plan)
	}
}

func TestNativeCheckMark(t *testing.T) {
	for _, tt := range []struct {
		name  string
		rules []NativeForwardStatus
		want  string
	}{
		{"disabled", nil, "--"},
		{"waiting", []NativeForwardStatus{{Configured: true, State: waitingForGuest}}, "ok"},
		{"listening", []NativeForwardStatus{{Configured: true, State: listenerEstablished}}, "ok"},
		{"uninspected", []NativeForwardStatus{{Configured: true, State: notInspected}}, "--"},
		{"configuration-drift", []NativeForwardStatus{{State: notInspected}}, "FAIL"},
		{"missing-listener", []NativeForwardStatus{{Configured: true, State: forwardingUnavailable}}, "FAIL"},
		{"failure-precedence", []NativeForwardStatus{{Configured: true, State: notInspected}, {Configured: true, State: forwardingUnavailable}}, "FAIL"},
	} {
		if got := nativeCheckMark(tt.rules); got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestDiffList(t *testing.T) {
	render := func(current, desired string) string {
		c, d := strings.Split(current, ""), strings.Split(desired, "")
		var b strings.Builder
		for _, op := range diffList(c, d, func(x, y string) bool { return x == y }) {
			switch op.mark {
			case '-':
				b.WriteString("-" + c[op.current])
			case '+':
				b.WriteString("+" + d[op.desired])
			default:
				b.WriteString(d[op.desired])
			}
		}
		return b.String()
	}
	for _, tc := range []struct{ current, desired, want string }{
		{"", "", ""}, {"ab", "ab", "ab"}, {"", "ab", "+a+b"}, {"ab", "", "-a-b"},
		{"ab", "ba", "-ab+a"}, {"abc", "ac", "a-bc"}, {"ac", "abc", "a+bc"}, {"axc", "ayc", "a-x+yc"}, {"abc", "xbz", "-a+xb-c+z"},
	} {
		if got := render(tc.current, tc.desired); got != tc.want {
			t.Errorf("diff %q -> %q: %q, want %q", tc.current, tc.desired, got, tc.want)
		}
	}
	if got := diffValue("", "x"); !reflect.DeepEqual(got, []line{{'+', "x"}}) {
		t.Errorf("addition: %+v", got)
	}
	if got := diffValue("x", "x"); got != nil {
		t.Errorf("unchanged value has lines: %+v", got)
	}
	ranged := portForward{Proto: "udp", HostIP: "127.0.0.1", HostPortRange: []int{8080, 8090}, GuestIP: "0.0.0.0", GuestPortRange: []int{3000, 3010}}
	if got := ranged.describe(); got != "lima  udp host 127.0.0.1:8080-8090 -> guest 0.0.0.0:3000-3010" {
		t.Errorf("range: %s", got)
	}
}
