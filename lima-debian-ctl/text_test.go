package main

import (
	"reflect"
	"strings"
	"testing"
)

func testRule(hostPort, guestPort int) portForward {
	no := false
	return portForward{GuestIP: "127.0.0.1", GuestIPMustBeZero: &no, GuestPort: guestPort, GuestPortRange: []int{guestPort, guestPort},
		HostIP: "127.0.0.1", HostPort: hostPort, HostPortRange: []int{hostPort, hostPort}, Proto: "tcp"}
}

// The plan reads like a diff: what the instance has and loses is "-", what
// the project adds is "+", what stays is unmarked.
func TestPlanTextIsADiff(t *testing.T) {
	shared := Mount{Host: "/src/shared", Guest: "/work/shared"}
	desiredRule := testRule(8080, 3000)
	p := Plan{
		Project: "service-a", Instance: "devbox", VMStatus: statusRunning, CurrentProject: "service-b", CurrentBackend: SSH,
		CurrentConfig: instanceConfig{
			Mounts:       []Mount{{Host: "/src/b", Guest: "/work/b"}, shared},
			PortForwards: append([]portForward{testRule(9001, 9000)}, ignoreAllForwards()...),
			Containerd:   instanceContainerd{User: true},
		},
		Mounts: []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}, shared},
		Edit:   true, Restart: true, ForwardingBackend: Native, ForwardAgent: true, HostLoopback: true,
		NativeForwards: []portForward{desiredRule}, NativePolicy: append([]portForward{desiredRule}, ignoreAllForwards()...),
		Forwards: []Forward{{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}},
		Reasons:  []string{limaDriftReason + "mounts, portForwards", "project switch or initial takeover", "previous activation is not ready"},
		Drift:    []string{"mounts", "portForwards"},
	}
	want := `Project    - service-b
           + service-a
VM           devbox (Running)
Actions      edit the Lima configuration, restart the VM
Reasons      project switch or initial takeover
             previous activation is not ready
Ports      - ssh
           + lima
Mounts     - /work/b <- /src/b (ro)
           + /work/a <- /src/a (rw)
             /work/shared <- /src/shared (ro)
Forwards   - lima  tcp host 127.0.0.1:9001 -> guest 127.0.0.1:9000
           + lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
             lima  ignore all other guest ports
             ssh   guest:1080 -> host 127.0.0.1:1080
SSH agent  - off
           + on
Inotify      off
Loopback     on
Containerd - user on
           + off
`
	if got := p.text(false); got != want {
		t.Fatalf("plan text:\n%s\nwant:\n%s", got, want)
	}
	if !p.pending() {
		t.Fatal("plan with actions is not pending")
	}

	// Colour only adds red to "-" lines and green to "+" lines.
	colored := p.text(true)
	if !strings.Contains(colored, "Project    \x1b[31m- service-b\x1b[0m\n           \x1b[32m+ service-a\x1b[0m\n") {
		t.Fatalf("coloured plan:\n%q", colored)
	}
	if stripped := strings.NewReplacer("\x1b[31m", "", "\x1b[32m", "", "\x1b[0m", "").Replace(colored); stripped != want {
		t.Fatalf("colour changed the text:\n%s", stripped)
	}
	if strings.Contains(colored, "\x1b[31m  ") || strings.Contains(colored, "\x1b[32m  ") {
		t.Fatalf("unchanged line coloured:\n%q", colored)
	}
}

// Nothing to do, a first activation and a stopped VM read differently, and
// only the first is not pending.
func TestPlanTextActionsAndPending(t *testing.T) {
	mounts := []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}
	inSync := Plan{Project: "service-a", CurrentProject: "service-a", Instance: "devbox", VMStatus: statusRunning,
		Mounts: mounts, CurrentConfig: instanceConfig{Mounts: mounts, PortForwards: ignoreAllForwards()},
		ForwardingBackend: Disabled, CurrentBackend: Disabled, NativePolicy: ignoreAllForwards(), HostLoopback: true}
	want := `Project      service-a
VM           devbox (Running)
Actions      none
Ports        none
Mounts       /work/a <- /src/a (rw)
Forwards     lima  ignore all other guest ports
SSH agent    off
Inotify      off
Loopback     on
Containerd   off
`
	got := inSync.text(true) // nothing to colour
	if got != want || inSync.pending() {
		t.Fatalf("in-sync plan (pending=%v):\n%s\nwant:\n%s", inSync.pending(), got, want)
	}

	stopped := inSync
	stopped.VMStatus = statusStopped
	if got := stopped.text(false); !strings.Contains(got, "Actions      start the VM\n") || !stopped.pending() {
		t.Fatalf("stopped plan (pending=%v):\n%s", stopped.pending(), got)
	}

	first := inSync
	first.CurrentProject, first.CurrentBackend, first.Takeover, first.Restart = "", "", true, true
	first.Reasons = []string{"project switch or initial takeover"}
	got = first.text(false)
	for _, want := range []string{"Project    + service-a\n", "Actions      take over the VM, restart the VM\n", "Ports      + none\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("first activation lacks %q:\n%s", want, got)
		}
	}
	if !first.pending() {
		t.Fatal("first activation is not pending")
	}
}

func TestStatusText(t *testing.T) {
	mounts := []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}
	rule := testRule(8080, 3000)
	rule.Static = true
	policy := append([]portForward{rule}, ignoreAllForwards()...)
	ready := Status{
		Instance: "devbox", VMStatus: statusRunning, Protected: true, SelectedProject: "service-a", Ready: true,
		State:  State{Project: "service-a", Phase: PhaseReady, PortForwarding: backendSelection{Backend: Native}},
		Mounts: mounts, CurrentMounts: mounts, ForwardingBackend: Native,
		NativePolicy: policy, CurrentPolicy: policy,
		NativeForwards: []NativeForwardStatus{{portForward: rule, Configured: true, State: waitingForGuest}},
		Forwards: []ForwardStatus{
			{Forward: Forward{Direction: HostToGuest, ListenPort: 9000, TargetHost: "127.0.0.1", TargetPort: 9001}, Listening: true},
			{Forward: Forward{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}},
		},
		SSHAgent:     SSHAgentStatus{Desired: true, Current: true, Available: true},
		HostLoopback: SettingStatus{Desired: true, Current: true},
	}
	want := `Project      service-a
VM           devbox (Running, protected)
Ready        yes
Ports        lima
Mounts       /work/a <- /src/a (rw)
Forwards     lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000 (static)  waiting for guest listener
             lima  ignore all other guest ports
             ssh   host:9000 -> guest 127.0.0.1:9001                         listening
             ssh   guest:1080 -> host 127.0.0.1:1080                         not listening
SSH agent    forwarded
Inotify      off
Loopback     on
Containerd   off
`
	if got := ready.text(true); got != want {
		t.Fatalf("status text:\n%s\nwant:\n%s", got, want)
	}

	// Drift is shown as the same diff the plan would show.
	drifted := ready
	drifted.Ready, drifted.Hint = false, "VM state has drifted (lima: mounts, portForwards, ssh.forwardAgent, mountInotify); run activate"
	drifted.State = State{Project: "service-b", Phase: PhaseIncomplete, PortForwarding: backendSelection{Backend: Native}}
	drifted.CurrentMounts = []Mount{{Host: "/src/b", Guest: "/work/b"}}
	drifted.CurrentPolicy = ignoreAllForwards()
	drifted.NativeForwards, drifted.Forwards = []NativeForwardStatus{{portForward: rule, State: notInspected}}, nil
	drifted.SSHAgent = SSHAgentStatus{Desired: true}
	drifted.MountInotify = SettingStatus{Current: true}
	want = `Project    - service-b
           + service-a
VM           devbox (Running, protected)
Ready        no
Hint         VM state has drifted (lima: mounts, portForwards, ssh.forwardAgent, mountInotify); run activate
Phase        incomplete
Ports        lima
Mounts     - /work/b <- /src/b (ro)
           + /work/a <- /src/a (rw)
Forwards   + lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000 (static)
             lima  ignore all other guest ports
SSH agent  - off
           + on
Inotify    - on
           + off
Loopback     on
Containerd   off
`
	if got := drifted.text(false); got != want {
		t.Fatalf("drifted status text:\n%s\nwant:\n%s", got, want)
	}

	missing := ready
	missing.SSHAgent.Available = false
	if got := missing.text(false); !strings.Contains(got, "SSH agent    on, but the socket is missing in the guest\n") {
		t.Fatalf("missing agent socket:\n%s", got)
	}
	missing.VMStatus = statusStopped
	if got := missing.text(false); !strings.Contains(got, "SSH agent    on\n") {
		t.Fatalf("agent on a stopped VM:\n%s", got)
	}
	if got := (Status{SelectedProject: "p"}).text(false); !strings.Contains(got, "Project    + p\n") || strings.Contains(got, "Phase") {
		t.Fatalf("unrecorded status:\n%s", got)
	}
}

// The list diff keeps what both sides share, in order, and marks the rest.
// It has no marks exactly when the lists are equal.
func TestDiffList(t *testing.T) {
	render := func(current, desired string) string {
		c, d := strings.Split(current, ""), strings.Split(desired, "")
		if current == "" {
			c = nil
		}
		if desired == "" {
			d = nil
		}
		var b strings.Builder
		for _, op := range diffList(c, d, func(x, y string) bool { return x == y }) {
			item := ""
			if op.mark == '-' {
				item = c[op.current]
			} else {
				item = d[op.desired]
			}
			if op.mark != ' ' {
				b.WriteByte(op.mark)
			}
			b.WriteString(item)
		}
		return b.String()
	}
	for _, tc := range []struct{ current, desired, want string }{
		{"", "", ""},
		{"ab", "ab", "ab"},
		{"", "ab", "+a+b"},
		{"ab", "", "-a-b"},
		{"ab", "ba", "-ab+a"},    // a reordered list is a difference
		{"abc", "ac", "a-bc"},    // removal in the middle
		{"ac", "abc", "a+bc"},    // addition in the middle
		{"axc", "ayc", "a-x+yc"}, // replacement: removal first
		{"abc", "xbz", "-a+xb-c+z"},
	} {
		if got := render(tc.current, tc.desired); got != tc.want {
			t.Errorf("diff %q -> %q: %q, want %q", tc.current, tc.desired, got, tc.want)
		}
	}
	ranged := portForward{Proto: "udp", HostIP: "127.0.0.1", HostPortRange: []int{8080, 8090}, GuestIP: "0.0.0.0", GuestPortRange: []int{3000, 3010}}
	if got := ranged.describe(); got != "lima  udp host 127.0.0.1:8080-8090 -> guest 0.0.0.0:3000-3010" {
		t.Errorf("port range: %q", got)
	}
	if got := diffValue("", "x"); !reflect.DeepEqual(got, []line{{'+', "x"}}) {
		t.Errorf("value that is only desired: %+v", got)
	}
}
