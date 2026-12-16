package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// current is what the instance has now, desired is what the project wants.
func TestPlanSeparatesCurrentFromDesired(t *testing.T) {
	a, c, f := nativeController(t)
	f.inst.Status = statusStopped
	if err := a.Store.save(State{Project: "other-project", PortForwarding: backendSelection{Backend: SSH}}); err != nil {
		t.Fatal(err)
	}
	disabled := false
	f.inst.Config.SSH.ForwardAgent = !c.forwardAgent()
	f.inst.Config.MountInotify = !c.mountInotify()
	f.inst.Config.NetworkOpts.HostLoopback = &disabled
	f.inst.Config.Containerd = instanceContainerd{System: true, User: true}
	f.inst.Config.Mounts = []Mount{{Host: "/old/source", Guest: "/work/old"}}
	f.inst.Config.PortForwards = append([]portForward{{GuestPort: 9000, HostPort: 9001, Proto: "tcp"}}, ignoreAllForwards()...)

	rec, err := a.plan(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	doc := rec.Plan.file()
	current, desired := doc.Current, doc.Desired
	if current.Project != "other-project" || current.PortForwarding.Backend != SSH || desired.Project != c.Project || desired.PortForwarding.Backend != c.Backend {
		t.Fatalf("wrong identities: %s", jsonString(doc))
	}
	if !reflect.DeepEqual(current.Lima.Mounts, f.inst.Config.Mounts) || !reflect.DeepEqual(desired.Lima.Mounts, c.Mounts) {
		t.Fatalf("wrong mount sides: %s", jsonString(doc))
	}
	if current.Lima.SSH.ForwardAgent != f.inst.Config.SSH.ForwardAgent || desired.Lima.SSH.ForwardAgent != c.forwardAgent() ||
		current.Lima.MountInotify != f.inst.Config.MountInotify || desired.Lima.MountInotify != c.mountInotify() {
		t.Fatalf("wrong boolean sides: %s", jsonString(doc))
	}
	if current.Lima.NetworkOpts.HostLoopback || !current.Lima.Containerd.System || !current.Lima.Containerd.User || !desired.Lima.Containerd.disabled() {
		t.Fatalf("wrong network/containerd sides: %s", jsonString(doc))
	}
	// The observed rule list is reported as is; nothing is derived from it.
	if !reflect.DeepEqual(current.Lima.Policy, f.inst.Config.PortForwards) || !reflect.DeepEqual(desired.Lima.Policy, c.forwardPolicy()) ||
		!reflect.DeepEqual(desired.Lima.PortForwards, c.NativeForwards) {
		t.Fatalf("wrong policies: %s", jsonString(doc))
	}
	if _, derived := jsonMap(t, current.Lima)["portForwards"]; derived {
		t.Fatalf("current side invents project rules: %s", jsonString(current))
	}
	if !doc.Changes.Edit || doc.Changes.Restart || !doc.Changes.ConfirmationRequired || len(doc.Changes.Drift) == 0 {
		t.Fatalf("wrong actions: %s", jsonString(doc))
	}
}

// Without recorded state the current side has no project or backend at all.
func TestPlanOmitsUnrecordedProjectAndBackend(t *testing.T) {
	a, c, f := nativeController(t)
	f.inst.Status = statusStopped
	rec, err := a.plan(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	doc := rec.Plan.file()
	current := jsonMap(t, doc.Current)
	if _, ok := current["project"]; ok || !doc.Changes.Takeover {
		t.Fatalf("unrecorded project shown: %s", jsonString(doc))
	}
	if _, ok := current["portForwarding"]; ok {
		t.Fatalf("unrecorded backend shown: %s", jsonString(doc))
	}
	if _, ok := current["lima"]; !ok {
		t.Fatalf("observed settings missing: %s", jsonString(doc))
	}
}

// The activation prompt shows a short summary instead of the plan document.
func TestPlanSummary(t *testing.T) {
	p := Plan{
		Project: "service-a", Instance: "devbox", VMStatus: statusRunning, CurrentProject: "service-b",
		CurrentConfig: instanceConfig{Mounts: []Mount{{Host: "/src/b", Guest: "/work/b"}}},
		Mounts:        []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}},
		Edit:          true, Restart: true,
		Reasons: []string{"native configuration or forwarding policy changed", "project switch or initial takeover"},
		Drift:   []string{"mounts", "mountInotify"},
	}
	want := `Project  service-b -> service-a
VM       devbox (Running)
Actions  edit the Lima configuration, restart the VM
Reasons  native configuration or forwarding policy changed
         project switch or initial takeover
Differs  lima: mounts, mountInotify
Mounts   - /work/b <- /src/b (ro)
         + /work/a <- /src/a (rw)
`
	if got := p.summary(); got != want {
		t.Fatalf("summary:\n%s\nwant:\n%s", got, want)
	}

	p = Plan{Project: "service-a", Instance: "devbox", VMStatus: statusStopped, Takeover: true, Mounts: p.Mounts, CurrentConfig: instanceConfig{Mounts: p.Mounts}}
	got := p.summary()
	if !strings.Contains(got, "service-a (no project recorded for this VM)") || !strings.Contains(got, "take over the VM") || strings.Contains(got, "Mounts") || strings.Contains(got, "Differs") {
		t.Fatalf("takeover summary:\n%s", got)
	}
}
