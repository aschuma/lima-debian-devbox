package main

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestTunnelsUseDedicatedSocketAndLoopback(t *testing.T) {
	a, c, f := testController(t)
	c.Forwards = []Forward{{GuestPort: 1080, TargetHost: "127.0.0.1", HostPort: 1080}}
	var calls []Command
	runner := runnerFunc(func(_ context.Context, call Command) (Result, error) {
		calls = append(calls, call)
		if strings.Contains(strings.Join(call.Args, " "), "-O exit") {
			_ = os.Remove(a.Store.Socket)
		}
		if strings.Contains(call.Args[len(call.Args)-1], listListeners) {
			return Result{Stdout: "tcp LISTEN 0 128 127.0.0.1:1080 0.0.0.0:*\n"}, nil
		}
		return Result{}, nil
	})
	tn := tunnels{r: runner, inst: f.inst, socket: a.Store.Socket}
	if err := tn.Start(context.Background(), c.Forwards); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 {
		t.Fatalf("expected tunnel start, master check and -R listener check, got %d calls", len(calls))
	}
	if !strings.Contains(strings.Join(calls[2].Args, " "), listListeners) {
		t.Fatal("guest-to-host listener was not checked on the guest")
	}
	start := strings.Join(calls[0].Args, " ")
	for _, want := range []string{"-S " + a.Store.Socket, "ExitOnForwardFailure=yes", "-R 127.0.0.1:1080:127.0.0.1:1080"} {
		if !strings.Contains(start, want) {
			t.Fatalf("missing tunnel option %s", want)
		}
	}
	if strings.Contains(start, "-L") {
		t.Fatal("reverse master contains a local SSH forward")
	}
	if !calls[0].Quiet {
		t.Fatal("daemonized ssh inherits capture pipes")
	}
	if err := os.WriteFile(a.Store.Socket, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := tn.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.Store.Socket); !os.IsNotExist(err) {
		t.Fatal("socket not removed")
	}
}
