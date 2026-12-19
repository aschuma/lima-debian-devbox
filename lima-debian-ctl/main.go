package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	exitUsage = 2
	// exitNotReady is returned by status when the project is not ready.
	exitNotReady = 3
	// exitPending is returned by plan --exit-code when activation has work to do.
	exitPending    = 4
	commandTimeout = 15 * time.Minute
)

const usage = `Usage: lima-debian-ctl COMMAND [--config FILE] [--json] [--yes] [--quiet] [--exit-code] [-- COMMAND...]

Commands:
  init        write a .devvm.yaml stub in the current directory
  plan        show what activate would change (no VM changes, no resolver run);
              with --exit-code, exit 4 when activation has work to do
  activate    make this project the VM's active project (may stop/restart it)
  provision   refresh this project's environment without restarting
  status      report readiness (exit 3 when not ready); never prints
              environment values
  shell       open a login shell in the project directory
  exec        run a command in the project directory: exec -- CMD [ARG...]
  deactivate  remove credentials and tunnels, then stop the VM
  stop        alias of deactivate

activate, provision, stop/deactivate, plan and status print human-readable results.
--json preserves structured results.
activate, provision and stop/deactivate progress goes to stderr; --quiet suppresses progress only.
Configuration is .devvm.yaml, searched upward from the current directory.
Project mise setup is never run.
`

// cliOptions are the flags shared by every command.
type cliOptions struct {
	config   string
	json     bool
	yes      bool
	exitCode bool // plan only
	quiet    bool // mutation commands: suppress progress, not results or errors
}

// cli bundles what command handlers need.
type cli struct {
	ctx        context.Context
	opts       cliOptions
	args       []string // positional arguments (exec only)
	controller Controller
	config     Config
	out        io.Writer
	stderr     io.Writer
	color      bool // gray old values and bold new values in text diffs
}

// useColor allows colour on a non-dumb terminal when NO_COLOR is unset.
func useColor(out io.Writer) bool {
	f, ok := out.(*os.File)
	_, noColor := os.LookupEnv("NO_COLOR")
	return ok && !noColor && os.Getenv("TERM") != "dumb" && isTerminal(f)
}

// handler runs one command and returns the process exit code.
type handler func(*cli) (int, error)

// commands maps names to handlers and declares which take the mutation lock.
var commands = map[string]struct {
	run   handler
	mutex bool
}{
	"plan":       {run: (*cli).plan},
	"status":     {run: (*cli).status},
	"shell":      {run: (*cli).shell},
	"exec":       {run: (*cli).exec},
	"activate":   {run: (*cli).activate, mutex: true},
	"provision":  {run: (*cli).provision, mutex: true},
	"deactivate": {run: (*cli).stop, mutex: true},
	"stop":       {run: (*cli).stop, mutex: true},
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	code, err := runCLI(ctx, os.Args[1:], ProcessRunner{}, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func runCLI(ctx context.Context, args []string, runner Runner, out, stderr io.Writer) (int, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, usage)
		return 0, nil
	}
	name := args[0]
	spec, known := commands[name]
	if !known && name != "init" {
		return exitUsage, fmt.Errorf("unknown command %q", name)
	}

	var opts cliOptions
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.config, "config", "", "project configuration file")
	flags.BoolVar(&opts.json, "json", false, "non-secret JSON output (not for shell/exec)")
	flags.BoolVar(&opts.yes, "yes", false, "approve mount replacement/restart without prompting")
	flags.BoolVar(&opts.exitCode, "exit-code", false, "plan: exit 4 when activation has work to do")
	flags.BoolVar(&opts.quiet, "quiet", false, "mutation commands: suppress progress output")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return exitUsage, err
	}
	isSession := name == "shell" || name == "exec"
	switch {
	case name != "exec" && flags.NArg() != 0:
		return exitUsage, errors.New("unexpected positional arguments")
	case opts.quiet && !spec.mutex:
		return exitUsage, errors.New("--quiet applies to activate, provision, stop and deactivate only")
	case opts.exitCode && name != "plan":
		return exitUsage, errors.New("--exit-code applies to plan only")
	case isSession && opts.json:
		return exitUsage, errors.New("shell/exec use native terminal output, not --json")
	case name == "exec" && flags.NArg() == 0:
		return exitUsage, errors.New("exec requires -- COMMAND [ARG...]")
	}
	if name == "init" {
		return 0, initConfig(opts.config, out)
	}

	c, err := loadConfig(opts.config)
	if err != nil {
		return 1, err
	}
	store, err := openStore(c.Instance)
	if err != nil {
		return 1, err
	}
	if !isSession {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, commandTimeout)
		defer cancel()
	}
	if spec.mutex {
		unlock, err := store.lock()
		if err != nil {
			return 1, err
		}
		defer unlock()
	}
	return spec.run(&cli{
		ctx:        ctx,
		opts:       opts,
		args:       flags.Args(),
		controller: Controller{Runner: runner, Store: store},
		config:     c,
		out:        out,
		stderr:     stderr,
		color:      useColor(out),
	})
}

// report keeps human results on stdout, or emits the unchanged JSON document.
func (k *cli) report(text string, document any) error {
	if k.opts.json {
		return json.NewEncoder(k.out).Encode(document)
	}
	_, err := io.WriteString(k.out, text)
	return err
}

func (k *cli) plan() (int, error) {
	rec, err := k.controller.plan(k.ctx, k.config)
	if err != nil {
		return 1, err
	}
	if err := k.report(rec.Plan.text(k.color), rec.Plan.file()); err != nil {
		return 1, err
	}
	if k.opts.exitCode && rec.Plan.pending() {
		return exitPending, nil
	}
	return 0, nil
}

func (k *cli) status() (int, error) {
	s, err := k.controller.Status(k.ctx, k.config)
	if err != nil {
		return 1, err
	}
	if err := k.report(s.text(k.color), s.file()); err != nil {
		return 1, err
	}
	if !s.Ready {
		return exitNotReady, nil
	}
	return 0, nil
}

func (k *cli) shell() (int, error) { return k.session(nil, true) }
func (k *cli) exec() (int, error)  { return k.session(k.args, false) }

func (k *cli) session(command []string, shell bool) (int, error) {
	// ssh -t forwards Ctrl-C to the remote; the host process must not act on it.
	signal.Ignore(os.Interrupt)
	return k.controller.Session(k.ctx, k.config, command, shell)
}

func (k *cli) activate() (int, error) {
	rec, err := k.controller.plan(k.ctx, k.config)
	if err != nil {
		return 1, err
	}
	approved := k.opts.yes
	if rec.Plan.ConfirmationRequired && !approved {
		if approved, err = k.confirm(rec.Plan); err != nil {
			return 1, err
		}
	}
	controller := k.progressController("activate")
	state, err := controller.Activate(k.ctx, k.config, rec, approved)
	if err != nil {
		return 1, err
	}
	return k.result(activationText(k.config), state)
}

// confirm shows the plan and asks on a terminal; non-interactive use must pass --yes.
func (k *cli) confirm(p Plan) (bool, error) {
	if k.opts.json {
		return false, errors.New("activation requires --yes; inspect plan first")
	}
	if !stdinIsTerminal() {
		return false, errors.New("activation requires --yes in non-interactive use; inspect plan first")
	}
	fmt.Fprint(k.out, p.text(k.color))
	fmt.Fprint(k.out, "This replaces the VM's mounts/automatic forwarding and may stop the VM and its sessions. Continue? [y/N] ")
	answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if strings.ToLower(strings.TrimSpace(answer)) != "y" {
		return false, errors.New("activation cancelled")
	}
	return true, nil
}

// result reports the outcome of a successful mutation command.
func (k *cli) result(text string, document any) (int, error) {
	if err := k.report(text, document); err != nil {
		return 1, err
	}
	return 0, nil
}

// progressController is the single mutation-output seam. Only explicitly safe
// lifecycle subprocesses are streamed; metadata, resolvers and guest output stay private.
func (k *cli) progressController(action string) Controller {
	controller := k.controller
	if !k.opts.quiet {
		color := useColor(k.stderr)
		progress := &progressOutput{out: k.stderr, color: color}
		progress.print(fmt.Sprintf("[%s] %s → %s", action, k.config.Project, k.config.Instance))
		controller.Runner = progressRunner{Runner: controller.Runner, out: k.stderr, color: color}
	}
	return controller
}

func (k *cli) provision() (int, error) {
	controller := k.progressController("provision")
	if err := controller.Provision(k.ctx, k.config); err != nil {
		return 1, err
	}
	document := map[string]string{
		"project":     k.config.Project,
		"environment": "refreshed; existing processes must restart to inherit changes",
	}
	text := fmt.Sprintf("✓ %s environment refreshed on %s — restart existing processes to use it.\n", k.config.Project, k.config.Instance)
	return k.result(text, document)
}

func (k *cli) stop() (int, error) {
	controller := k.progressController("stop")
	state, err := controller.Stop(k.ctx, k.config)
	if err != nil {
		return 1, err
	}
	text := fmt.Sprintf("✓ %s stopped — %s deactivated. Run 'lima-debian-ctl activate' to resume.\n", k.config.Instance, k.config.Project)
	return k.result(text, state)
}

const configTemplate = `# yaml-language-server: $schema=https://raw.githubusercontent.com/aschuma/lima-debian-devbox/main/lima-debian-ctl/schema.json
schemaVersion: 2
project: %s
instance: %q

# Credentials: host argv printing literal KEY=value lines.
# environment:
#   resolver: ["./scripts/dev-env"]
#   timeoutSeconds: %d

# Optional reverse forwarding (guest -> host via SSH).
# reverseTunnels:
#   forwards:
#     - guestPort: 1080
#       hostPort: 1080

# Original Lima attribute names. Unsupported fields are rejected.
lima:
  mounts:
    - location: "."
      mountPoint: %s
      writable: true
  ssh:
    forwardAgent: false
  mountInotify: false
  networkOpts:
    # Set false to block guest access to host loopback (VZ, no user-v2).
    hostLoopback: true
  portForwards: []
  # Optional local forwarding: replace the empty portForwards above.
  # portForwards:
  #   - guestPort: 3000
  #     hostPort: 8080
  #     proto: tcp
  #     static: false
`

// initConfig writes a fresh .devvm.yaml and refuses to overwrite one.
func initConfig(filename string, out io.Writer) error {
	if filename == "" {
		filename = configName
	}
	abs, err := filepath.Abs(filename)
	if err != nil {
		return err
	}
	name := filepath.Base(filepath.Dir(abs))
	if !identifier.MatchString(name) {
		name = "my-project"
	}
	text := fmt.Sprintf(configTemplate, jsonString(name), defaultInstance, defaultTimeoutSecs, jsonString(guestMountRoot+name))
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Fprintf(out, "✓ Created %s — edit it, then run 'lima-debian-ctl plan'.\n", abs)
	return nil
}
