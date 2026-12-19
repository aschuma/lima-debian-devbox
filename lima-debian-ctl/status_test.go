package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The status document mirrors .devvm.yaml and uses Lima's field names.
func TestStatusFileMirrorsConfigShape(t *testing.T) {
	no := false
	var current, desired limaSettings
	current.Mounts = []Mount{{Host: "/old", Guest: "/work/old"}}
	current.SSH.ForwardAgent, current.NetworkOpts.HostLoopback = true, true
	desired.SSH.ForwardAgent, desired.NetworkOpts.HostLoopback, desired.MountInotify = true, true, true
	s := Status{
		Instance: "devbox", VMStatus: statusRunning, Protected: true, SelectedProject: "service-a",
		State: State{Project: "service-a", Phase: PhaseReady, ConfigHash: "abc", PortForwarding: backendSelection{Backend: Native}},
		Ready: true, ForwardingBackend: Native,
		Forwards: []ForwardStatus{
			{Forward: Forward{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}, Listening: true},
		},
		Current: current, Desired: desired, AgentAvailable: true, Drift: []string{"mounts"},
		NativeForwards: []NativeForwardStatus{{
			portForward: portForward{GuestIP: "127.0.0.1", GuestIPMustBeZero: &no, GuestPort: 3000, GuestPortRange: []int{3000, 3000}, HostIP: "127.0.0.1", HostPort: 8080, HostPortRange: []int{8080, 8080}, Proto: "tcp"},
			Configured:  true, Listening: true, State: listenerEstablished, GuestListeners: []string{"tcp:127.0.0.1:3000"},
		}},
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(jsonString(s.file())), &got); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{
		"outputVersion": 6,
		"project": "service-a", "instance": "devbox", "status": "Running", "protected": true, "ready": true,
		"state": {"project": "service-a", "root": "", "configHash": "abc", "phase": "ready", "portForwarding": {"backend": "lima"}},
		"portForwarding": {"backend": "lima"},
		"reverseTunnels": {"healthy": true, "forwards": [{"guestPort": 1080, "targetHost": "127.0.0.1", "hostPort": 1080, "listening": true}]},
		"nativeForwards": {"healthy": true, "forwards": [{"guestIP": "127.0.0.1", "guestIPMustBeZero": false, "guestPort": 3000, "guestPortRange": [3000, 3000],
			"hostIP": "127.0.0.1", "hostPort": 8080, "hostPortRange": [8080, 8080], "proto": "tcp",
			"configured": true, "listening": true, "state": "listening", "guestListeners": ["tcp:127.0.0.1:3000"]}]},
		"lima": {
			"drift": ["mounts"],
			"mounts": {"desired": [], "current": [{"location": "/old", "mountPoint": "/work/old", "writable": false}]},
			"portForwards": {"desired": [], "current": []},
			"ssh": {"forwardAgent": {"desired": true, "current": true, "available": true}},
			"mountInotify": {"desired": true, "current": false},
			"networkOpts": {"hostLoopback": {"desired": true, "current": true}},
			"containerd": {"desired": {"system": false, "user": false}, "current": {"system": false, "user": false}}
		}
	}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("status document:\n got %s\nwant %s", jsonString(got), jsonString(want))
	}
}

// Without custom forwards both tunnel sections are empty lists, never null.
func TestStatusFileEmptyCollections(t *testing.T) {
	text := jsonString(Status{}.file())
	for _, want := range []string{`"reverseTunnels":{"healthy":true,"forwards":[]}`, `"nativeForwards":{"healthy":true,"forwards":[]}`, `"drift":[]`, `"mounts":{"desired":[],"current":[]}`, `"portForwards":{"desired":[],"current":[]}`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s in %s", want, text)
		}
	}
}

func TestNativeStatusReportsDriftPerRule(t *testing.T) {
	a, c, f := nativeController(t)
	c.NativeForwards = append(c.NativeForwards, portForward{GuestPort: 3001, HostPort: 8081})
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := activate(t, a, ctx, c, true); err != nil {
		t.Fatal(err)
	}
	f.inst.Config.PortForwards[1] = portForward{GuestPort: 3001, HostPort: 9000}
	for _, vm := range []string{statusRunning, statusStopped} {
		f.inst.Status = vm
		s, err := a.Status(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		if s.Ready || len(s.NativeForwards) != 2 || !s.NativeForwards[0].Configured || s.NativeForwards[1].Configured {
			t.Fatalf("%s status with one changed rule: %+v", vm, s)
		}
		if vm == statusRunning && s.NativeForwards[0].State == notInspected {
			t.Fatal("running listeners not inspected")
		}
	}
}

// The plan document has the .devvm.yaml shape and camelCase keys.
func TestPlanFileMirrorsConfigShape(t *testing.T) {
	rule := portForward{GuestPort: 3000, HostPort: 8080, Proto: "tcp"}
	current := limaSettings{Mounts: []Mount{{Host: "/src/b", Guest: "/work/b"}}, Containerd: instanceContainerd{User: true}}
	current.NetworkOpts.HostLoopback = true
	desired := limaSettings{Mounts: []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}, MountInotify: true,
		PortForwards: append([]portForward{rule}, ignoreAllForwards()...)}
	desired.SSH.ForwardAgent, desired.NetworkOpts.HostLoopback = true, true
	p := Plan{
		Project: "service-a", Instance: "devbox", VMStatus: statusRunning, CurrentProject: "service-b",
		CurrentBackend: Disabled, ForwardingBackend: Native, Current: current, Desired: desired,
		Forwards: []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}},
		Restart:  true, ConfirmationRequired: true, NativeForwards: []portForward{rule},
		Reasons: []string{"project switch or initial takeover"}, Drift: []string{"mounts", "containerd"},
	}
	var got, want map[string]any
	if err := json.Unmarshal([]byte(jsonString(p.file())), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{
		"outputVersion": 6, "instance": "devbox", "status": "Running",
		"changes": {"restart": true, "edit": false, "takeover": false, "confirmationRequired": true,
		"reasons": ["project switch or initial takeover"], "drift": ["mounts", "containerd"]},
		"current": {
			"project": "service-b", "portForwarding": {"backend": "none"},
			"lima": {
				"mounts": [{"location": "/src/b", "mountPoint": "/work/b", "writable": false}],
				"ssh": {"forwardAgent": false}, "mountInotify": false,
				"networkOpts": {"hostLoopback": true}, "containerd": {"system": false, "user": true},
				"portForwards": []
			}
		},
		"desired": {
		"project": "service-a", "portForwarding": {"backend": "lima"},
		"reverseTunnels": {"forwards": [{"guestPort": 1080, "targetHost": "127.0.0.1", "hostPort": 1080}]},
		"lima": {
			"ssh": {"forwardAgent": true},
			"mountInotify": true,
			"networkOpts": {"hostLoopback": true},
			"containerd": {"system": false, "user": false},
			"mounts": [{"location": "/src/a", "mountPoint": "/work/a", "writable": true}],
			"portForwards": [{"guestPort": 3000, "hostPort": 8080, "proto": "tcp"},
				{"guestIP": "0.0.0.0", "guestIPMustBeZero": false, "proto": "any", "ignore": true}]
		}
		}
	}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan document:\n got %s\nwant %s", jsonString(got), jsonString(want))
	}
	if text := jsonString(Plan{}.file()); strings.Contains(text, "null") {
		t.Fatalf("empty plan has null lists: %s", text)
	}
}

// The plan's current side is what is recorded and observed, never a guess:
// without state it has no project or backend; with state it names them.
func TestPlanCurrentSideIsRecordedAndObserved(t *testing.T) {
	a, c, f := nativeController(t)
	f.inst.Status = statusStopped
	f.inst.Config.Mounts = []Mount{{Host: "/old/source", Guest: "/work/old"}}
	plan := func() planFile {
		t.Helper()
		rec, err := a.plan(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Plan.file()
	}
	doc := plan()
	current := jsonMap(t, doc.Current)
	if current["project"] != nil || current["portForwarding"] != nil || current["lima"] == nil || !doc.Changes.Takeover {
		t.Fatalf("unrecorded project or backend shown: %s", jsonString(doc))
	}
	if err := a.Store.save(State{Project: "other-project", PortForwarding: backendSelection{Backend: Disabled}}); err != nil {
		t.Fatal(err)
	}
	doc = plan()
	if doc.Current.Project != "other-project" || doc.Current.PortForwarding.Backend != Disabled ||
		doc.Desired.Project != c.Project || doc.Desired.PortForwarding.Backend != Native || doc.Changes.Takeover {
		t.Fatalf("wrong identities: %s", jsonString(doc))
	}
	if !reflect.DeepEqual(doc.Current.Lima.Mounts, f.inst.Config.Mounts) || !reflect.DeepEqual(doc.Desired.Lima.Mounts, c.Mounts) {
		t.Fatalf("current and desired sides are mixed up: %s", jsonString(doc))
	}
	// A stopped VM is edited without a restart, which still needs approval.
	if !doc.Changes.Edit || doc.Changes.Restart || !doc.Changes.ConfirmationRequired {
		t.Fatalf("wrong actions: %s", jsonString(doc))
	}
}

func jsonMap(t *testing.T, v any) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(jsonString(v)), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// limaSide reduces status's lima section to one side of its {desired, current}
// pairs, which gives it the shape of the plan's desired.lima or current.lima.
func limaSide(v any, side string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	if value, paired := m[side]; paired {
		return value
	}
	out := make(map[string]any, len(m))
	for key, value := range m {
		out[key] = limaSide(value, side)
	}
	return out
}

// Status and plan describe the Lima settings with the same attributes, value
// types and values: status.lima.X.desired is plan.desired.lima.X and
// status.lima.X.current is plan.current.lima.X, at every nesting level.
func TestStatusAndPlanDescribeLimaSettingsIdentically(t *testing.T) {
	for _, vm := range []string{statusRunning, statusStopped} {
		t.Run(vm, func(t *testing.T) {
			a, c, f := nativeController(t)
			f.inst.Status = vm
			// Make every setting differ so a swapped side cannot go unnoticed.
			c.ForwardAgent, c.MountInotify = !f.inst.Config.SSH.ForwardAgent, !f.inst.Config.MountInotify
			off := !c.HostLoopback
			f.inst.Config.NetworkOpts.HostLoopback = &off
			f.inst.Config.Containerd.User = true
			f.inst.Config.Mounts = []Mount{{Host: "/old", Guest: "/work/old"}}
			f.inst.Config.PortForwards = []portForward{{GuestPort: 9000, HostPort: 9001, Proto: "tcp"}}

			rec, err := a.plan(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			s, err := a.Status(context.Background(), c)
			if err != nil {
				t.Fatal(err)
			}
			plan, status := jsonMap(t, rec.Plan.file()), jsonMap(t, s.file())
			lima := status["lima"].(map[string]any)

			wantDrift := []any{"mounts", "portForwards", "ssh.forwardAgent", "mountInotify", "networkOpts.hostLoopback", "containerd"}
			if drift := plan["changes"].(map[string]any)["drift"]; !reflect.DeepEqual(drift, wantDrift) || !reflect.DeepEqual(lima["drift"], wantDrift) {
				t.Fatalf("drift: plan %v, status %v", drift, lima["drift"])
			}
			delete(lima, "drift")

			desired, current := limaSide(lima, "desired"), limaSide(lima, "current")
			if want := plan["desired"].(map[string]any)["lima"]; !reflect.DeepEqual(desired, want) {
				t.Errorf("desired side:\nstatus %s\n  plan %s", jsonString(desired), jsonString(want))
			}
			if want := plan["current"].(map[string]any)["lima"]; !reflect.DeepEqual(current, want) {
				t.Errorf("current side:\nstatus %s\n  plan %s", jsonString(current), jsonString(want))
			}
		})
	}
}

// diffMarks counts the "-" and "+" lines of a plan or status text.
func diffMarks(text string) int {
	marks := 0
	for _, l := range strings.Split(text, "\n") {
		if len(l) > 15 && (l[14] == '-' || l[14] == '+') && l[15] == ' ' {
			marks++
		}
	}
	return marks
}

// Mounts are compared as readiness compares them: exactly and in order. An
// unexpected, missing, changed or reordered mount is reported as drift by
// status and plan alike, and status names it in the hint.
func TestMountDriftIsReportedConsistently(t *testing.T) {
	second := Mount{Host: "/src/second", Guest: "/work/second"}
	extra := Mount{Host: "/src/extra", Guest: "/work/extra"}
	cases := map[string]func(desired []Mount) []Mount{
		"extra":     func(d []Mount) []Mount { return append(append([]Mount{}, d...), extra) },
		"missing":   func(d []Mount) []Mount { return d[:1] },
		"reordered": func(d []Mount) []Mount { return []Mount{d[1], d[0]} },
		"changed": func(d []Mount) []Mount {
			changed := append([]Mount{}, d...)
			changed[0].Writable = !changed[0].Writable
			return changed
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			a, c, f := nativeController(t)
			c.Mounts = append(c.Mounts, second)
			ctx := context.Background()
			if _, err := activate(t, a, ctx, c, true); err != nil {
				t.Fatal(err)
			}
			s, err := a.Status(ctx, c)
			if err != nil || !s.Ready || len(s.Drift) != 0 {
				t.Fatalf("activated project is not in sync: %+v, %v", s, err)
			}
			// Without drift neither text has a diff line.
			rec, err := a.plan(ctx, c)
			if err != nil || diffMarks(rec.Plan.text(false)) != 0 || diffMarks(s.text(false)) != 0 {
				t.Fatalf("diff without drift (%v):\n%s\n%s", err, rec.Plan.text(false), s.text(false))
			}

			f.inst.Config.Mounts = mutate(c.Mounts)
			if s, err = a.Status(ctx, c); err != nil {
				t.Fatal(err)
			}
			if s.Ready || !reflect.DeepEqual(s.Drift, []string{"mounts"}) || !strings.Contains(s.Hint, "lima: mounts") {
				t.Fatalf("status hides mount drift: ready=%v drift=%v hint=%q", s.Ready, s.Drift, s.Hint)
			}
			doc := s.file().Lima.Mounts
			if !reflect.DeepEqual(doc.Current, f.inst.Config.Mounts) || !reflect.DeepEqual(doc.Desired, c.Mounts) {
				t.Fatalf("status mounts: %s", jsonString(doc))
			}
			if rec, err = a.plan(ctx, c); err != nil {
				t.Fatal(err)
			}
			if !rec.Plan.Edit || !reflect.DeepEqual(rec.Plan.Drift, s.Drift) {
				t.Fatalf("plan disagrees with status: %+v", rec.Plan)
			}
			// Both texts show the drift as the same diff of the Mounts row.
			planText, statusText := rec.Plan.text(false), s.text(false)
			if diffMarks(planText) == 0 || diffMarks(planText) != diffMarks(statusText) {
				t.Fatalf("diff lines differ:\n%s\n%s", planText, statusText)
			}
		})
	}
}
