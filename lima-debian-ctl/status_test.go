package main

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

// The status document mirrors .devvm.yaml and uses Lima's field names.
func TestStatusFileMirrorsConfigShape(t *testing.T) {
	no := false
	s := Status{
		Instance: "devbox", VMStatus: statusRunning, Protected: true, SelectedProject: "service-a",
		State: State{Project: "service-a", Phase: PhaseReady, ConfigHash: "abc", PortForwarding: backendSelection{Backend: Native}},
		Ready: true, ForwardingBackend: Native,
		Forwards: []ForwardStatus{
			{Forward: Forward{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}, Listening: true},
			{Forward: Forward{Direction: HostToGuest, ListenPort: 8080, TargetHost: "127.0.0.1", TargetPort: 3000}},
		},
		SSHAgent:      SSHAgentStatus{Desired: true, Current: true, Available: true},
		MountInotify:  SettingStatus{Desired: true},
		HostLoopback:  SettingStatus{Desired: true, Current: true},
		CurrentMounts: []Mount{{Host: "/old", Guest: "/work/old"}}, Drift: []string{"mounts"},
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
		"outputVersion": 2,
		"project": "service-a", "instance": "devbox", "status": "Running", "protected": true, "ready": true,
		"state": {"project": "service-a", "root": "", "configHash": "abc", "phase": "ready", "portForwarding": {"backend": "lima"}},
		"portForwarding": {"backend": "lima"},
		"localTunnels": {"healthy": false, "forwards": [{"listenPort": 8080, "targetHost": "127.0.0.1", "targetPort": 3000, "listening": false}]},
		"reverseTunnels": {"healthy": true, "forwards": [{"listenPort": 1080, "targetHost": "127.0.0.1", "targetPort": 1080, "listening": true}]},
		"lima": {
			"drift": ["mounts"],
			"mounts": {"desired": [], "current": [{"location": "/old", "mountPoint": "/work/old", "writable": false}]},
			"portForwardPolicy": {"desired": [], "current": []},
			"ssh": {"forwardAgent": {"desired": true, "current": true, "available": true}},
			"mountInotify": {"desired": true, "current": false},
			"networkOpts": {"hostLoopback": {"desired": true, "current": true}},
			"containerd": {"desired": {"system": false, "user": false}, "current": {"system": false, "user": false}},
			"portForwards": [{"guestIP": "127.0.0.1", "guestIPMustBeZero": false, "guestPort": 3000, "guestPortRange": [3000, 3000],
				"hostIP": "127.0.0.1", "hostPort": 8080, "hostPortRange": [8080, 8080], "proto": "tcp",
				"configured": true, "listening": true, "state": "listening", "guestListeners": ["tcp:127.0.0.1:3000"]}]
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
	for _, want := range []string{`"localTunnels":{"healthy":true,"forwards":[]}`, `"reverseTunnels":{"healthy":true,"forwards":[]}`, `"portForwards":[]`, `"drift":[]`, `"mounts":{"desired":[],"current":[]}`, `"portForwardPolicy":{"desired":[],"current":[]}`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %s in %s", want, text)
		}
	}
}

// A stopped VM still lists the configured native rules and tunnels.
func TestStatusStoppedListsConfiguredForwards(t *testing.T) {
	a, c, f := nativeController(t)
	c.Forwards = []Forward{{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}}
	f.inst.Status = statusStopped
	s, err := a.Status(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if s.Ready || len(s.NativeForwards) != len(c.NativeForwards) || len(s.NativeForwards) == 0 || s.NativeForwards[0].State != notInspected {
		t.Fatalf("stopped status dropped native rules: %+v", s)
	}
	doc := s.file()
	if len(doc.Lima.PortForwards) != len(c.NativeForwards) || !doc.LocalTunnels.Healthy || doc.ReverseTunnels.Healthy || len(doc.ReverseTunnels.Forwards) != 1 {
		t.Fatalf("stopped status document: %s", jsonString(doc))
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
	mounts := []Mount{{Host: "/src/a", Guest: "/work/a", Writable: true}}
	rule := portForward{GuestPort: 3000, HostPort: 8080, Proto: "tcp"}
	p := Plan{
		Project: "service-a", Instance: "devbox", VMStatus: statusRunning, CurrentProject: "service-b",
		CurrentBackend: SSH,
		CurrentConfig:  instanceConfig{Mounts: []Mount{{Host: "/src/b", Guest: "/work/b"}}, Containerd: instanceContainerd{User: true}},
		Mounts:         mounts,
		ForwardAgent:   true, MountInotify: true, HostLoopback: true,
		Forwards: []Forward{{Direction: GuestToHost, ListenPort: 1080, TargetHost: "127.0.0.1", TargetPort: 1080}},
		Restart:  true, ConfirmationRequired: true, ForwardingBackend: Native,
		NativeForwards: []portForward{rule}, NativePolicy: append([]portForward{rule}, ignoreAllForwards()...),
		Reasons: []string{"project switch or initial takeover"}, Drift: []string{"mounts", "containerd"},
	}
	var got, want map[string]any
	if err := json.Unmarshal([]byte(jsonString(p.file())), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{
		"outputVersion": 2, "instance": "devbox", "status": "Running",
		"changes": {"restart": true, "edit": false, "takeover": false, "confirmationRequired": true,
		"reasons": ["project switch or initial takeover"], "drift": ["mounts", "containerd"]},
		"current": {
			"project": "service-b", "portForwarding": {"backend": "ssh"},
			"lima": {
				"mounts": [{"location": "/src/b", "mountPoint": "/work/b", "writable": false}],
				"ssh": {"forwardAgent": false}, "mountInotify": false,
				"networkOpts": {"hostLoopback": true}, "containerd": {"system": false, "user": true},
				"portForwardPolicy": []
			}
		},
		"desired": {
		"project": "service-a", "portForwarding": {"backend": "lima"},
		"localTunnels": {"forwards": []},
		"reverseTunnels": {"forwards": [{"listenPort": 1080, "targetHost": "127.0.0.1", "targetPort": 1080}]},
		"lima": {
			"ssh": {"forwardAgent": true},
			"mountInotify": true,
			"networkOpts": {"hostLoopback": true},
			"containerd": {"system": false, "user": false},
			"mounts": [{"location": "/src/a", "mountPoint": "/work/a", "writable": true}],
			"portForwards": [{"guestPort": 3000, "hostPort": 8080, "proto": "tcp"}],
			"portForwardPolicy": [{"guestPort": 3000, "hostPort": 8080, "proto": "tcp"},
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

// Lima applies rules in order, so a matching rule at another position is drift.
func TestNativeRuleStatusIsPositional(t *testing.T) {
	_, c, _ := nativeController(t)
	shadowed := append(ignoreAllForwards(), c.NativeForwards...)
	if s := nativeRuleStatus(0, c.NativeForwards[0], shadowed); s.Configured {
		t.Fatalf("rule behind the catch-all ignore rule reported configured: %+v", s)
	}
	if s := nativeRuleStatus(0, c.NativeForwards[0], c.forwardPolicy()); !s.Configured {
		t.Fatalf("rule at its position not configured: %+v", s)
	}
}

func TestStoreRejectsMixedState(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	for _, record := range []string{`{"portForwarding":{},"forwarding_backend":"lima"}`, `{"configHash":"h","boot_id":null}`} {
		if err := os.WriteFile(store.statePath(), []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.load(); err == nil || !strings.Contains(err.Error(), "mixed legacy and current") {
			t.Fatalf("load(%s): %v", record, err)
		}
	}
}

// State has one JSON form; files written by earlier versions still load.
func TestStateSingleFormatAndLegacyLoad(t *testing.T) {
	store := Store{Dir: t.TempDir()}
	legacy := `{"project":"p","root":"/r","config_hash":"h","phase":"ready","boot_id":"b","forwarding_backend":"lima","native_transport":"grpc","host_agent_pid":7}`
	if err := os.WriteFile(store.statePath(), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	want := State{Project: "p", Root: "/r", ConfigHash: "h", Phase: PhaseReady, BootID: "b", PortForwarding: backendSelection{Backend: Native}, NativeTransport: "grpc", HostAgentPID: 7}
	state, err := store.load()
	if err != nil || state != want {
		t.Fatalf("legacy state: %+v, %v", state, err)
	}
	if err := store.save(state); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(store.statePath())
	if err != nil || strings.Contains(string(data), "_") || !strings.Contains(string(data), `"configHash": "h"`) {
		t.Fatalf("state not rewritten in the current form: %s, %v", data, err)
	}
	if state, err = store.load(); err != nil || state != want {
		t.Fatalf("current state: %+v, %v", state, err)
	}
	if text := jsonString(State{}); strings.Contains(text, "portForwarding") {
		t.Fatalf("empty state reports a backend: %s", text)
	}
}
