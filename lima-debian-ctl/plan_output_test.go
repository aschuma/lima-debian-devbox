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
	// Both sides carry the complete rule list under Lima's own key.
	if !reflect.DeepEqual(current.Lima.PortForwards, f.inst.Config.PortForwards) || !reflect.DeepEqual(desired.Lima.PortForwards, c.forwardPolicy()) {
		t.Fatalf("wrong rule lists: %s", jsonString(doc))
	}
	if text := jsonString(doc); strings.Contains(text, "portForwardPolicy") {
		t.Fatalf("duplicate rule list: %s", text)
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
