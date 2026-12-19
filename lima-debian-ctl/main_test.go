package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestCLIInitAndValidation(t *testing.T) {
	file := filepath.Join(t.TempDir(), configName)
	var out, stderr bytes.Buffer
	code, err := runCLI(context.Background(), []string{"init", "--config", file}, nil, &out, &stderr)
	if err != nil || code != 0 {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"containerd", "portForwarding", "backend:"} {
		if strings.Contains(string(data), removed) {
			t.Fatalf("init exposes removed setting %s: %s", removed, data)
		}
	}
	if !strings.Contains(out.String(), "✓ Created ") || !strings.Contains(out.String(), "lima-debian-ctl plan") {
		t.Fatalf("init lacks success/next action: %s", out.String())
	}
	c, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if c.Instance != "devbox" || len(c.Mounts) != 1 {
		t.Fatal("invalid initialized config")
	}
	if _, err := runCLI(context.Background(), []string{"init", "--config", file}, nil, &out, &stderr); err == nil {
		t.Fatal("init overwrote config")
	}
	for _, args := range [][]string{{"unknown"}, {"exec"}, {"shell", "--json"}, {"status", "unexpected"}, {"status", "--quiet"}} {
		if _, err := runCLI(context.Background(), args, nil, &out, &stderr); err == nil {
			t.Fatalf("accepted invalid CLI args %v", args)
		}
	}
	for _, args := range [][]string{nil, {"--help"}, {"plan", "--help"}} {
		if _, err := runCLI(context.Background(), args, nil, &out, &stderr); err != nil {
			t.Fatal(err)
		}
	}
}
func TestCLIPlanActivateProvisionStatusStop(t *testing.T) {
	_, c, f := testController(t)
	// OpenSSH has a small Unix socket path limit; use a short isolated HOME.
	home, err := os.MkdirTemp("/tmp", "ldc-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	p := projectFile{SchemaVersion: c.SchemaVersion, Project: c.Project, Instance: c.Instance}
	p.Environment = environmentConfig{Resolver: c.Environment.Resolver, TimeoutSeconds: &c.Environment.TimeoutSeconds}
	p.Lima.Mounts = c.Mounts
	p.Lima.SSH.ForwardAgent = c.ForwardAgent
	data, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.File, data, 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	run := func(command string, extra ...string) {
		t.Helper()
		out.Reset()
		args := append([]string{command, "--config", c.File, "--json"}, extra...)
		if _, err := runCLI(context.Background(), args, f, &out, &stderr); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "secret") {
			t.Fatal("CLI output leaked credentials")
		}
	}
	// exit runs a command and checks its exit code and output.
	exit := func(want int, wantOut string, args ...string) {
		t.Helper()
		out.Reset()
		code, err := runCLI(context.Background(), append(args, "--config", c.File), f, &out, &stderr)
		if err != nil || code != want || !strings.Contains(out.String(), wantOut) {
			t.Fatalf("%v: exit %d (want %d), err %v, output:\n%s", args, code, want, err, out.String())
		}
	}
	run("plan")
	// Text by default, the document with --json; exit codes tell scripts
	// whether activation is pending (opt-in) and whether the project is ready.
	exit(0, "take over the VM", "plan")
	exit(exitPending, "take over the VM", "plan", "--exit-code")
	exit(exitPending, `"outputVersion":6`, "plan", "--exit-code", "--json")
	exit(exitNotReady, "Ready       no\n", "status")
	exit(exitNotReady, `"ready":false`, "status", "--json")
	if code, err := runCLI(context.Background(), []string{"status", "--exit-code", "--config", c.File}, f, &out, &stderr); err == nil || code != exitUsage {
		t.Fatalf("status --exit-code: exit %d, %v", code, err)
	}
	if _, err := runCLI(context.Background(), []string{"activate", "--config", c.File, "--json"}, f, &out, &stderr); err == nil {
		t.Fatal("JSON activation did not require explicit approval")
	}
	stderr.Reset()
	run("activate", "--yes")
	if !strings.Contains(stderr.String(), "[activate]") || strings.Contains(stderr.String(), "\x1b[") {
		t.Fatalf("activation progress missing or styled on redirected stderr: %q", stderr.String())
	}
	if !json.Valid(out.Bytes()) || strings.Contains(out.String(), "✓ ") {
		t.Fatalf("activate --json changed its wire format: %s", out.String())
	}
	run("status")
	if !strings.Contains(out.String(), `"ready":true`) {
		t.Fatal("status did not report readiness")
	}
	exit(0, "Ready       yes\n", "status")
	exit(0, "Actions     none\n", "plan", "--exit-code")
	stderr.Reset()
	exit(0, "✓ "+c.Project+" activated on "+c.Instance, "activate", "--yes", "--quiet")
	if stderr.Len() != 0 {
		t.Fatalf("quiet activation printed progress: %s", stderr.String())
	}
	run("provision")
	stderr.Reset()
	exit(0, "✓ "+c.Project+" environment refreshed", "provision", "--quiet")
	if stderr.Len() != 0 {
		t.Fatalf("quiet provision printed progress: %s", stderr.String())
	}
	stderr.Reset()
	run("deactivate")
	if !json.Valid(out.Bytes()) || !strings.Contains(stderr.String(), "[stop]") {
		t.Fatalf("deactivate changed JSON/progress: %s, %s", out.String(), stderr.String())
	}
	stderr.Reset()
	exit(0, "✓ "+c.Instance+" stopped", "stop", "--quiet")
	if stderr.Len() != 0 {
		t.Fatalf("quiet stop printed progress: %s", stderr.String())
	}
	exit(exitNotReady, "Ready       no\n", "status")
	exit(exitPending, "start the VM", "plan", "--exit-code")
}

func TestStopAndDeactivateOutput(t *testing.T) {
	for _, alias := range []string{"stop", "deactivate"} {
		for _, mode := range []struct {
			name        string
			json, quiet bool
		}{{"text", false, false}, {"json", true, false}, {"quiet", false, true}} {
			t.Run(alias+"/"+mode.name, func(t *testing.T) {
				a, c, f := testController(t)
				if _, err := activate(t, a, context.Background(), c, true); err != nil {
					t.Fatal(err)
				}
				a.Runner = runnerFunc(func(ctx context.Context, call Command) (Result, error) {
					result, err := f.Run(ctx, call)
					if call.Name == "limactl" && call.Args[0] == "stop" {
						result.Stdout = "VM shutdown complete\n"
						if call.Output != nil {
							_, _ = io.WriteString(call.Output, result.Stdout)
						}
					}
					if call.Name == "ssh" {
						result.Stderr = "PRIVATE_GUEST_OUTPUT"
					}
					return result, err
				})
				var out, stderr bytes.Buffer
				k := &cli{ctx: context.Background(), config: c, controller: a, out: &out, stderr: &stderr, opts: cliOptions{json: mode.json, quiet: mode.quiet}}
				code, err := commands[alias].run(k)
				if err != nil || code != 0 {
					t.Fatalf("stop failed: %d, %v", code, err)
				}
				if mode.json {
					var state State
					if err := json.Unmarshal(out.Bytes(), &state); err != nil || state.Phase != PhaseStopped {
						t.Fatalf("changed stop JSON: %s, %v", out.String(), err)
					}
				} else if !strings.HasPrefix(out.String(), "✓ devbox stopped") || !strings.Contains(out.String(), "lima-debian-ctl activate") {
					t.Fatalf("bad stop summary: %s", out.String())
				}
				if mode.quiet {
					if stderr.Len() != 0 {
						t.Fatalf("quiet stop printed progress: %s", stderr.String())
					}
				} else if !strings.Contains(stderr.String(), "[stop] "+c.Project+" → devbox") || strings.Count(stderr.String(), "VM shutdown complete") != 1 {
					t.Fatalf("missing/duplicated stop progress: %s", stderr.String())
				}
				if strings.Contains(out.String()+stderr.String(), "PRIVATE_GUEST_OUTPUT") || strings.Contains(stderr.String(), "\x1b[") {
					t.Fatal("private output leaked or redirected progress styled")
				}
			})
		}
	}
}

func TestStopFailureHasProgressButNoSuccess(t *testing.T) {
	a, c, f := testController(t)
	if _, err := activate(t, a, context.Background(), c, true); err != nil {
		t.Fatal(err)
	}
	a.Runner = runnerFunc(func(ctx context.Context, call Command) (Result, error) {
		if call.Name == "limactl" && call.Args[0] == "stop" {
			return Result{Code: 1, Stderr: "shutdown failed\n"}, nil
		}
		return f.Run(ctx, call)
	})
	var out, stderr bytes.Buffer
	k := &cli{ctx: context.Background(), config: c, controller: a, out: &out, stderr: &stderr}
	code, err := k.stop()
	if err == nil || code != 1 || out.Len() != 0 || !strings.Contains(err.Error(), "shutdown failed") || !strings.Contains(stderr.String(), "[stop] stopping VM") {
		t.Fatalf("misreported stop failure: %d, %v, %s, %s", code, err, out.String(), stderr.String())
	}
}

func TestStopCleanupFailureDoesNotPrintSuccessOrPrivateOutput(t *testing.T) {
	a, c, f := testController(t)
	if _, err := activate(t, a, context.Background(), c, true); err != nil {
		t.Fatal(err)
	}
	a.Runner = runnerFunc(func(ctx context.Context, call Command) (Result, error) {
		if call.Name == "ssh" && strings.Contains(call.Args[len(call.Args)-1], "guest clear") {
			return Result{Code: 1, Stderr: "PRIVATE_CLEANUP_ERROR"}, nil
		}
		return f.Run(ctx, call)
	})
	var out, stderr bytes.Buffer
	k := &cli{ctx: context.Background(), config: c, controller: a, out: &out, stderr: &stderr}
	code, err := k.stop()
	if err == nil || code != 1 || out.Len() != 0 || f.inst.Status != statusStopped {
		t.Fatalf("misreported cleanup failure: %d, %v, %s, %s", code, err, out.String(), f.inst.Status)
	}
	if strings.Contains(stderr.String()+err.Error(), "PRIVATE_CLEANUP_ERROR") {
		t.Fatal("private cleanup diagnostic leaked")
	}
}

func TestProvisionOutputKeepsResolverAndGuestValuesPrivate(t *testing.T) {
	for _, mode := range []struct {
		name        string
		json, quiet bool
	}{{"text", false, false}, {"json", true, false}, {"quiet", false, true}} {
		t.Run(mode.name, func(t *testing.T) {
			a, c, _ := testController(t)
			c.Environment.Resolver = []string{"resolver"}
			if _, err := activate(t, a, context.Background(), c, true); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			k := &cli{ctx: context.Background(), config: c, controller: a, out: &out, stderr: &stderr, opts: cliOptions{json: mode.json, quiet: mode.quiet}}
			code, err := k.provision()
			if err != nil || code != 0 {
				t.Fatalf("provision failed: %d, %v", code, err)
			}
			if mode.json {
				var doc map[string]string
				if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc["project"] != c.Project || doc["environment"] != "refreshed; existing processes must restart to inherit changes" {
					t.Fatalf("changed provision JSON: %s, %v", out.String(), err)
				}
			} else if !strings.Contains(out.String(), "environment refreshed") || !strings.Contains(out.String(), "restart existing processes") {
				t.Fatalf("missing provision summary: %s", out.String())
			}
			if mode.quiet && stderr.Len() != 0 || !mode.quiet && !strings.Contains(stderr.String(), "[provision]") {
				t.Fatalf("wrong provision progress: %s", stderr.String())
			}
			if strings.Contains(out.String()+stderr.String(), "TOKEN=secret") {
				t.Fatal("credential resolver output leaked")
			}
		})
	}
}
