package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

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
		if len(l) > 12 && (l[11] == '-' || l[11] == '+') && l[12] == ' ' {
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
