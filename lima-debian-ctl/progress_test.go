package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestProgressPreservesResultsAndHidesPrivateCommands(t *testing.T) {
	for _, c := range []Command{
		{Name: "resolver", Args: []string{"secret-argument"}, Input: "secret-stdin"},
		{Name: "limactl", Args: []string{"start"}}, // a resolver can use this executable too
		{Name: "ssh", Quiet: true, Progress: true},
	} {
		var out bytes.Buffer
		r := progressRunner{Runner: runnerFunc(func(context.Context, Command) (Result, error) {
			return Result{Stdout: "private-output", Stderr: "private-error", Code: 23}, nil
		}), out: &out, color: true}
		result, err := r.Run(context.Background(), c)
		if err != nil || result.Code != 23 || result.Stdout != "private-output" || out.Len() != 0 {
			t.Fatalf("private output exposed or result changed: %q, %+v, %v", out.String(), result, err)
		}
	}
	var out bytes.Buffer
	r := progressRunner{Runner: runnerFunc(func(_ context.Context, c Command) (Result, error) {
		if c.Output == nil {
			t.Fatal("safe command lacks streaming writer")
		}
		_, _ = io.WriteString(c.Output, "started\nwarning\n")
		return Result{Stdout: "started\n", Stderr: "warning\n", Code: 17}, nil
	}), out: &out, color: true}
	result, err := r.Run(context.Background(), Command{Name: "limactl", Args: []string{"start", "private-argument"}, Input: "private-stdin", Progress: true})
	if err != nil || result.Code != 17 {
		t.Fatalf("result changed: %+v, %v", result, err)
	}
	for _, want := range []string{"\x1b[90m[start] starting VM\x1b[0m", "started", "warning"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q: %q", want, out.String())
		}
	}
	if strings.Contains(out.String(), "private-") {
		t.Fatal("arguments or stdin exposed")
	}
}

func TestProgressSanitizesAndBoundsChildOutput(t *testing.T) {
	var out bytes.Buffer
	p := &progressOutput{out: &out}
	for _, chunk := range []string{"\x1b[", "31mhello\x1b[0m\n", "\x1b]52;c;", "hidden-payload\x1b", "\\world\x00\u0085\r\n", strings.Repeat("x", progressLineLimit+100) + "\n"} {
		_, _ = p.Write([]byte(chunk))
	}
	p.flush()
	text := out.String()
	if strings.ContainsAny(text, "\x1b\x00\r") || strings.Contains(text, "hidden-payload") || !strings.Contains(text, "hello") || !strings.Contains(text, "world") || !strings.Contains(text, "[line truncated]") {
		t.Fatalf("unsafe or missing sanitized output: %q", text)
	}
	for i := 0; i < 100; i++ {
		_, _ = p.Write([]byte(strings.Repeat("z", progressLineLimit) + "\n"))
	}
	if out.Len() > progressOutputLimit+200 || strings.Count(out.String(), "additional command output suppressed") != 1 {
		t.Fatalf("display cap failed: %d bytes", out.Len())
	}
}

type progressSignal struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	seen chan struct{}
	once sync.Once
}

func (w *progressSignal) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if strings.Contains(w.buf.String(), "first-line") {
		w.once.Do(func() { close(w.seen) })
	}
	return n, err
}

func TestProgressStreamsBeforeCommandExitsAndPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := &progressSignal{seen: make(chan struct{})}
	r := progressRunner{Runner: ProcessRunner{}, out: out}
	type outcome struct {
		result Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := r.Run(ctx, Command{Name: "/bin/sh", Args: []string{"-c", "printf 'first-line\\n'; sleep 30"}, Progress: true})
		done <- outcome{result, err}
	}()
	select {
	case <-out.seen:
	case result := <-done:
		t.Fatalf("command exited before streaming: %+v", result)
	case <-ctx.Done():
		t.Fatal("output was buffered until process completion")
	}
	cancel()
	result := <-done
	if result.err == nil || result.result.Code != exitInterrupted || !strings.Contains(result.result.Stdout, "first-line") {
		t.Fatalf("streaming broke capture/cancellation: %+v", result)
	}
}

func TestProgressHandlesConcurrentStreams(t *testing.T) {
	var out bytes.Buffer
	p := &progressOutput{out: &out}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_, _ = io.WriteString(p, "line\n")
			}
		}()
	}
	wg.Wait()
	if strings.Count(out.String(), "line\n") != 40 {
		t.Fatalf("lost concurrent output: %s", out.String())
	}
}
