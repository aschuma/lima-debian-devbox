package main

import (
	"bytes"
	"context"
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
	for _, args := range [][]string{{"unknown"}, {"exec"}, {"shell", "--json"}, {"status", "unexpected"}} {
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
	p.PortForwarding.Backend = c.Backend
	p.Lima.Mounts = c.Mounts
	p.Lima.SSH.ForwardAgent = c.forwardAgent()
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
	exit(0, "Actions      take over the VM", "plan")
	exit(exitPending, "Actions      take over the VM", "plan", "--exit-code")
	exit(exitPending, `"outputVersion":3`, "plan", "--exit-code", "--json")
	exit(exitNotReady, "Ready        no\n", "status")
	exit(exitNotReady, `"ready":false`, "status", "--json")
	if code, err := runCLI(context.Background(), []string{"status", "--exit-code", "--config", c.File}, f, &out, &stderr); err == nil || code != exitUsage {
		t.Fatalf("status --exit-code: exit %d, %v", code, err)
	}
	if _, err := runCLI(context.Background(), []string{"activate", "--config", c.File, "--json"}, f, &out, &stderr); err == nil {
		t.Fatal("JSON activation did not require explicit approval")
	}
	run("activate", "--yes")
	run("status")
	if !strings.Contains(out.String(), `"ready":true`) {
		t.Fatal("status did not report readiness")
	}
	exit(0, "Ready        yes\n", "status")
	exit(0, "Actions      none\n", "plan", "--exit-code")
	run("provision")
	run("deactivate")
	exit(exitNotReady, "Ready        no\n", "status")
	exit(exitPending, "Actions      ", "plan", "--exit-code")
}
