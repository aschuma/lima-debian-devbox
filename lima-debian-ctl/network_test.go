package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestYAMLHostLoopbackDefaultsAndHash(t *testing.T) {
	c := testConfig(t, "project")
	writeProject(t, c, yamlProject)
	base, err := loadConfig(c.File)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"networkOpts: null", "networkOpts: {}", "networkOpts: {hostLoopback: null}", "networkOpts: {hostLoopback: true}", "networkOpts: {hostLoopback: false}"} {
		t.Run(setting, func(t *testing.T) {
			writeProject(t, c, yamlProject+"  "+setting+"\n")
			got, err := loadConfig(c.File)
			if err != nil {
				t.Fatal(err)
			}
			want := !strings.Contains(setting, "false")
			if got.HostLoopback != want {
				t.Fatalf("hostLoopback = %v, want %v", got.HostLoopback, want)
			}
			if (configHash(base) == configHash(got)) != want {
				t.Fatal("hash does not reflect effective hostLoopback setting")
			}
		})
	}
}

func TestHostLoopbackActivationDriftAndStatus(t *testing.T) {
	a, c, f := testController(t)
	ctx := context.Background()
	for _, enabled := range []bool{true, false, true} {
		c.HostLoopback = enabled
		if _, err := activate(t, a, ctx, c, true); err != nil {
			t.Fatal(err)
		}
		if f.inst.Config.NetworkOpts.hostLoopback() != enabled {
			t.Fatalf("activate did not set hostLoopback to %v", enabled)
		}
		s, err := a.Status(ctx, c)
		if err != nil || !s.Ready || s.HostLoopback.Desired != enabled || s.HostLoopback.Current != enabled {
			t.Fatalf("incorrect loopback status: %+v, %v", s, err)
		}
		rec, err := a.plan(ctx, c)
		if err != nil || rec.Plan.Edit || rec.Plan.Restart {
			t.Fatalf("matching project is not idempotent: %+v, %v", rec.Plan, err)
		}
		// External drift must invalidate readiness and plan a stop/edit/start.
		other := !enabled
		f.inst.Config.NetworkOpts.HostLoopback = &other
		s, err = a.Status(ctx, c)
		if err != nil || s.Ready || s.HostLoopback.Current != other {
			t.Fatalf("status ignored hostLoopback drift: %+v, %v", s, err)
		}
		rec, err = a.plan(ctx, c)
		if err != nil || !rec.Plan.Edit || !rec.Plan.Restart || !rec.Plan.ConfirmationRequired {
			t.Fatalf("drift did not plan approved restart: %+v, %v", rec.Plan, err)
		}
		if _, err := a.Activate(ctx, c, rec, true); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHostLoopbackRequiresVZBeforeMutation(t *testing.T) {
	a, c, f := testController(t)
	c.HostLoopback = false
	f.inst.Config.VMType = "qemu"
	if _, err := activate(t, a, context.Background(), c, true); err == nil || !strings.Contains(err.Error(), "requires vmType: vz") {
		t.Fatalf("accepted unsupported hostLoopback: %v", err)
	}
	for _, call := range f.calls {
		if call.Name != "limactl" || (call.Args[0] != "--version" && call.Args[0] != "list") {
			t.Fatalf("mutated unsupported VM: %+v", call)
		}
	}
	// Enabling the native default does not restrict other drivers.
	c.HostLoopback = true
	if _, err := a.plan(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceHostLoopbackNativeDefault(t *testing.T) {
	for _, raw := range []string{`{}`, `{"networkOpts":null}`, `{"networkOpts":{"hostLoopback":null}}`, `{"networkOpts":{"hostLoopback":true}}`} {
		var inst Instance
		if err := json.Unmarshal([]byte(raw), &inst.Config); err != nil {
			t.Fatal(err)
		}
		if !inst.Config.NetworkOpts.hostLoopback() {
			t.Fatalf("missing/null setting did not default true: %s", raw)
		}
	}
}
