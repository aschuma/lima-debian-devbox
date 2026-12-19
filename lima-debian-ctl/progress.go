package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
)

const progressLineLimit = 2048
const progressOutputLimit = 64 << 10

// progressRunner streams only commands explicitly marked safe by their caller.
// Resolver/guest commands remain private, even if their executable is limactl.
type progressRunner struct {
	Runner
	out   io.Writer
	color bool
}

// progressLabels name the Lima lifecycle steps; arguments are never shown.
var progressLabels = map[string]string{
	"protect": "[protect] protecting shared VM",
	"stop":    "[stop] stopping VM",
	"edit":    "[edit] updating project configuration",
	"start":   "[start] starting VM",
}

func (r progressRunner) Run(ctx context.Context, c Command) (Result, error) {
	if !c.Progress || c.Quiet || c.Interactive {
		return r.Runner.Run(ctx, c)
	}
	p := &progressOutput{out: r.out, color: r.color}
	label := "[command] running command"
	if c.Name == "limactl" && len(c.Args) > 0 && progressLabels[c.Args[0]] != "" {
		label = progressLabels[c.Args[0]]
	}
	p.print(label)
	c.Output = p
	result, err := r.Runner.Run(ctx, c)
	p.flush()
	return result, err
}

// progressOutput is shared by stdout/stderr copying goroutines. It strips ANSI
// control sequences across writes and bounds both partial lines and total logs.
// Logging is best-effort: a closed stderr must not interrupt a VM mutation.
type progressOutput struct {
	mu            sync.Mutex
	out           io.Writer
	color         bool
	line          []byte
	state         byte
	displayed     int
	truncated     bool
	lineTruncated bool
}

func (p *progressOutput) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, b := range data {
		switch p.state {
		case 1: // ESC
			switch b {
			case '[':
				p.state = 2
			case ']', 'P', '^', '_':
				p.state = 3
			default:
				p.state = 0
			}
		case 2: // CSI: discard through its final byte
			if b >= 0x40 && b <= 0x7e {
				p.state = 0
			}
		case 3: // OSC/DCS/APC/PM: discard through BEL or ST
			if b == 7 {
				p.state = 0
			} else if b == 27 {
				p.state = 4
			}
		case 4:
			if b == '\\' {
				p.state = 0
			} else if b != 27 {
				p.state = 3
			}
		default:
			switch {
			case b == 27:
				p.state = 1
			case b == '\n' || b == '\r':
				p.flushLocked()
			case b == '\t':
				p.appendByte(' ')
			case b >= 32 && b != 127:
				p.appendByte(b)
			}
		}
	}
	return len(data), nil
}

func (p *progressOutput) appendByte(b byte) {
	if len(p.line) < progressLineLimit {
		p.line = append(p.line, b)
	} else {
		p.lineTruncated = true
	}
}

func (p *progressOutput) flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushLocked()
}

func (p *progressOutput) flushLocked() {
	text := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(p.line), "�"))
	if p.lineTruncated {
		text += " … [line truncated]"
	}
	if strings.TrimSpace(text) != "" {
		p.print("    " + text)
	}
	p.line = p.line[:0]
	p.lineTruncated = false
}

func (p *progressOutput) print(text string) {
	if p.out == nil {
		return
	}
	if p.displayed+len(text) > progressOutputLimit {
		if !p.truncated {
			p.truncated = true
			p.printLine("    … [additional command output suppressed]")
		}
		return
	}
	p.displayed += len(text)
	p.printLine(text)
}

func (p *progressOutput) printLine(text string) {
	if p.color {
		_, _ = fmt.Fprintf(p.out, "\x1b[90m%s\x1b[0m\n", text)
	} else {
		_, _ = fmt.Fprintln(p.out, text)
	}
}
