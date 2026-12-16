package main

import (
	"strings"
	"testing"
)

func TestPlanText(t *testing.T) {
	no := false
	p := Plan{
		Project: "service-a", Instance: "devbox", VMStatus: statusRunning, CurrentProject: "service-b",
		CurrentConfig: instanceConfig{Mounts: []Mount{{Host: "/src/b", Guest: "/work/b"}}},
		Mounts:        []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}},
		Edit:          true, Restart: true, ForwardingBackend: Native,
		NativeForwards: []portForward{{GuestIP: "127.0.0.1", GuestIPMustBeZero: &no, GuestPort: 3000, GuestPortRange: []int{3000, 3000},
			HostIP: "127.0.0.1", HostPort: 8080, HostPortRange: []int{8080, 8080}, Proto: "tcp"}},
		Forwards: []Forward{{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}},
		Reasons:  []string{"Lima settings differ from the project: mounts", "project switch or initial takeover"},
		Drift:    []string{"mounts"},
	}
	want := `Project   service-b -> service-a
VM        devbox (Running)
Actions   edit the Lima configuration, restart the VM
Reasons   Lima settings differ from the project: mounts
          project switch or initial takeover
Mounts    - /work/b <- /src/b (ro)
          + /work/a <- /src/a (rw)
Ports     lima
Forwards  lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
          ssh   guest:1080 -> host 127.0.0.1:1080
`
	if got := p.text(); got != want {
		t.Fatalf("plan text:\n%s\nwant:\n%s", got, want)
	}
	if !p.pending() {
		t.Fatal("plan with actions is not pending")
	}
}

// Nothing to do, a first activation and a stopped VM read differently, and
// only the first is not pending.
func TestPlanTextActionsAndPending(t *testing.T) {
	mounts := []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}
	inSync := Plan{Project: "service-a", CurrentProject: "service-a", Instance: "devbox", VMStatus: statusRunning,
		Mounts: mounts, CurrentConfig: instanceConfig{Mounts: mounts}, ForwardingBackend: Disabled}
	want := `Project   service-a
VM        devbox (Running)
Actions   none
Mounts    /work/a <- /src/a (rw)
Ports     none
`
	if got := inSync.text(); got != want || inSync.pending() {
		t.Fatalf("in-sync plan (pending=%v):\n%s\nwant:\n%s", inSync.pending(), got, want)
	}

	stopped := inSync
	stopped.VMStatus = statusStopped
	if got := stopped.text(); !strings.Contains(got, "Actions   start the VM\n") || !stopped.pending() {
		t.Fatalf("stopped plan (pending=%v):\n%s", stopped.pending(), got)
	}

	first := inSync
	first.CurrentProject, first.Takeover, first.Restart = "", true, true
	first.Reasons = []string{"project switch or initial takeover"}
	got := first.text()
	if !strings.Contains(got, "Project   service-a (no project recorded for this VM)\n") || !strings.Contains(got, "Actions   take over the VM, restart the VM\n") || !first.pending() {
		t.Fatalf("first activation:\n%s", got)
	}
}

func TestStatusText(t *testing.T) {
	mounts := []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}
	native := NativeForwardStatus{
		portForward: portForward{GuestIP: "127.0.0.1", GuestPort: 3000, GuestPortRange: []int{3000, 3010}, HostIP: "127.0.0.1", HostPort: 8080, HostPortRange: []int{8080, 8090}, Proto: "tcp", Static: true},
		Configured:  true, State: waitingForGuest,
	}
	ready := Status{
		Instance: "devbox", VMStatus: statusRunning, Protected: true, SelectedProject: "service-a", Ready: true,
		State:  State{Project: "service-a", Phase: PhaseReady},
		Mounts: mounts, CurrentMounts: mounts, ForwardingBackend: Native,
		NativeForwards: []NativeForwardStatus{native},
		Forwards: []ForwardStatus{
			{Forward: Forward{Direction: HostToGuest, ListenPort: 9000, TargetHost: "127.0.0.1", TargetPort: 9001}, Listening: true},
			{Forward: Forward{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}},
		},
		SSHAgent: SSHAgentStatus{Desired: true, Current: true, Available: true},
	}
	want := `Project   service-a
VM        devbox (Running, protected)
Ready     yes
Mounts    /work/a <- /src/a (rw)
Ports     lima
Forwards  lima  tcp host 127.0.0.1:8080-8090 -> guest 127.0.0.1:3000-3010 (static)  waiting for guest listener
          ssh   host:9000 -> guest 127.0.0.1:9001                                   listening
          ssh   guest:1080 -> host 127.0.0.1:1080                                   not listening
SSH agent forwarded
`
	if got := ready.text(); got != want {
		t.Fatalf("status text:\n%s\nwant:\n%s", got, want)
	}

	drifted := ready
	drifted.Ready, drifted.Hint = false, "VM state has drifted (lima: mounts, ssh.forwardAgent); run activate"
	drifted.State = State{Project: "service-b", Phase: PhaseIncomplete}
	drifted.CurrentMounts = []Mount{{Host: "/src/b", Guest: "/work/b"}}
	drifted.NativeForwards, drifted.Forwards = []NativeForwardStatus{{portForward: native.portForward, State: notInspected}}, nil
	drifted.SSHAgent = SSHAgentStatus{Desired: true}
	drifted.Drift = []string{"mounts", "ssh.forwardAgent"}
	want = `Project   service-a
VM        devbox (Running, protected)
Ready     no
Hint      VM state has drifted (lima: mounts, ssh.forwardAgent); run activate
Active    service-b (incomplete)
Mounts    - /work/b <- /src/b (ro)
          + /work/a <- /src/a (rw)
Ports     lima
Forwards  lima  tcp host 127.0.0.1:8080-8090 -> guest 127.0.0.1:3000-3010 (static)  not configured
SSH agent desired on, currently off
Drift     lima: mounts, ssh.forwardAgent
`
	if got := drifted.text(); got != want {
		t.Fatalf("drifted status text:\n%s\nwant:\n%s", got, want)
	}

	for agent, want := range map[SSHAgentStatus]string{
		{}:                             "off",
		{Desired: true, Current: true}: "on, but the socket is missing in the guest",
		{Current: true}:                "desired off, currently on",
	} {
		if got := agent.describe(true); got != want {
			t.Errorf("agent %+v: %q, want %q", agent, got, want)
		}
	}
	if got := (SSHAgentStatus{Desired: true, Current: true}).describe(false); got != "on" {
		t.Errorf("agent on a stopped VM: %q", got)
	}
	if got := (Status{SelectedProject: "p"}).text(); !strings.Contains(got, "Active    no project recorded for this VM\n") {
		t.Fatalf("unrecorded status:\n%s", got)
	}
}
