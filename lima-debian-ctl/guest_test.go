package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

// The fake machine answers the probe without running it, so run the real
// script once: on this host the helper, the agent socket and usually ss are
// missing, and a failed command must leave no section.
func TestProbeScriptRunsAndOmitsFailedSections(t *testing.T) {
	if _, err := exec.LookPath("/bin/bash"); err != nil {
		t.Skip("bash not installed")
	}
	t.Setenv("HOME", t.TempDir()) // no personal login profile
	t.Setenv("LIMA_DEBIAN_CTL_PROJECT", "from-login-shell")
	r := runnerFunc(func(ctx context.Context, c Command) (Result, error) {
		// What sshd would run: the last argument, through the remote shell.
		return ProcessRunner{}.Run(ctx, Command{Name: "/bin/sh", Args: []string{"-c", c.Args[len(c.Args)-1]}})
	})
	probe, err := newGuest(r, Instance{}).Probe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if probe.BootID != "" || probe.Project != "" || probe.Agent || probe.LoginProject != "from-login-shell" {
		t.Fatalf("unexpected probe: %+v", probe)
	}
	if err := probe.environmentError(Config{Project: "from-login-shell"}); err == nil || !strings.Contains(err.Error(), "readiness check") {
		t.Fatalf("missing environment file accepted: %v", err)
	}
}
