# lima-debian-ctl

`lima-debian-ctl` makes one project at a time the active project of a shared
Lima VM. Activating a project sets the VM's mounts, credentials and port
forwarding to what the project's `.devvm.yaml` declares. Tools, caches and
Docker images on the VM disk are not touched.

For a first run, follow the [quick start](../QUICKSTART.md). How the controller
decides whether a project is ready is described in [State management](../docs/state.md).

## Contents

- [Requirements](#requirements)
- [Commands](#commands)
- [Configuration](#configuration)
- [Port forwarding](#port-forwarding)
- [Credentials](#credentials)
- [Output](#output)
- [Security limits](#security-limits)
- [Development](#development)

## Requirements

| Where | What |
| --- | --- |
| Host | Lima 2.3.0 or newer (stable release), OpenSSH |
| Host, only with `lima.portForwards` rules | `ps` and `lsof` |
| Host, to build | Go 1.26 or newer |
| Guest | The helpers installed by `./lima-debian-provision/provision.sh --tags project-session` |

The VM must exist and be provisioned. The controller never creates a VM, never
runs project tooling such as `mise`, and has no background process.

```bash
just install    # go install; prints where the binary went
```

## Commands

```text
lima-debian-ctl COMMAND [--config FILE] [--json] [--yes] [--quiet] [--exit-code] [-- COMMAND...]
```

| Command | Changes the VM | Effect |
| --- | --- | --- |
| `init` | no | Write a `.devvm.yaml` stub into the current directory. Never overwrites. |
| `plan` | no | Show what `activate` would change. Does not run the resolver. |
| `activate` | yes | Make this project the active project. |
| `provision` | credentials only | Run the resolver again and replace the credentials. No restart. |
| `status` | no | Report whether the project is ready, and why not. |
| `shell` | no | Open a login shell in the project directory. |
| `exec -- CMD [ARG...]` | no | Run a command in the project directory and return its exit status. |
| `stop`, `deactivate` | yes | Remove the credentials, close the reverse tunnels, stop the VM. The two names are identical. |

| Flag | Applies to | Meaning |
| --- | --- | --- |
| `--config FILE` | all | Read this file instead of searching upward for `.devvm.yaml`; with `init`, write to this path instead. |
| `--json` | `plan`, `status`, `activate`, `provision`, `stop`, `deactivate` | Print the result as JSON. `init` always prints text. |
| `--yes` | `activate` | Skip the approval prompt. Required if the plan needs approval and stdin is not a terminal or `--json` is set. |
| `--quiet` | `activate`, `provision`, `stop`, `deactivate` | Suppress progress. The result and errors are still printed. |
| `--exit-code` | `plan` | Exit `4` when activation has work to do. |

### What `activate` does

1. Compute the plan from the project file, the recorded state and Lima's
   metadata.
2. Ask for approval if the plan takes over the VM, edits its configuration or
   restarts it.
3. Run the resolver on the host. A failure here leaves the VM untouched.
4. Back up `lima.yaml` on takeover or before an edit, and protect the instance
   against `limactl delete` if it is not already protected.
5. Close the previous project's reverse tunnels. If the plan calls for a
   restart, stop the VM; apply any required edits and start it if stopped.
6. Upload the credentials, open the reverse tunnels, wait for native forwarding.
7. Verify that the guest helper and a login shell both see the project, then
   record the activation as ready.

The VM is restarted when the Lima settings differ, when the project changes, or
when the recorded activation phase is not `ready`. With local rules, a stale
or unverified host-agent PID or guest boot ID also triggers a restart.
Everything running in the VM ends with a restart. Changing only reverse tunnels
or the resolver on an otherwise ready VM needs `activate`, but no restart or approval.

Once `activating` is recorded, a failure triggers cleanup: the controller
tries to close the tunnels and remove the credentials. It stops the VM if native
forwarding could otherwise stay exposed or the VM state cannot be determined. The activation is recorded as incomplete. Fix the cause and run
`activate` again.

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success. For `status`: the project is ready. |
| `1` | Error. |
| `2` | Usage error. |
| `3` | `status`: the project is not ready. |
| `4` | `plan --exit-code`: activation has work to do. |

`exec` returns the remote command's exit status once the command runs.
`plan` does not check credentials or forwarding health; use `status` to test
readiness.

## Configuration

`init` writes a stub. A complete file looks like this:

```yaml
schemaVersion: 2
project: service-a
instance: devbox

environment:
  resolver: ["./scripts/dev-env"]
  timeoutSeconds: 60

reverseTunnels:
  forwards:
    - guestPort: 1080
      hostPort: 1080

lima:
  mounts:
    - location: "."
      mountPoint: /work/service-a
      writable: true
  ssh:
    forwardAgent: true
  mountInotify: false
  networkOpts:
    hostLoopback: true
  portForwards:
    - guestPort: 3000
      hostPort: 8080
      proto: tcp
```

The file contains no credentials and can be committed. Settings under `lima`
use Lima's own names, nesting and types. Everything else belongs to the
controller.

### Fields

| Field | Default | Meaning and limits |
| --- | --- | --- |
| `schemaVersion` | required | Must be `2`. |
| `project` | required | 1–63 ASCII letters, digits, `-`, or `_`; starts with a letter or digit. |
| `instance` | `devbox` | Name of the Lima instance. Same character rules. |
| `environment.resolver` | none | Command and arguments that print the credentials. See [Credentials](#credentials). |
| `environment.timeoutSeconds` | `60` | Resolver timeout, 1–600. |
| `reverseTunnels.forwards[]` | none | Guest → host TCP tunnels. See [Reverse tunnels](#reverse-tunnels). |
| `lima.mounts[]` | required | At least one mount. The first is the working directory of `shell` and `exec`. |
| `lima.mounts[].location` | required | Host directory. Relative to the config file, absolute, or `~/…`. Must exist. |
| `lima.mounts[].mountPoint` | required | Guest path beneath `/work/`. |
| `lima.mounts[].writable` | `false` | Mount read-write. |
| `lima.ssh.forwardAgent` | `false` | Forward the host SSH agent into the guest. |
| `lima.mountInotify` | `false` | Forward file-change events from host to guest. Experimental in Lima. |
| `lima.networkOpts.hostLoopback` | `true` | Let the guest reach host loopback services. See [Host loopback](#host-loopback). |
| `lima.portForwards[]` | none | Host → guest forwarding rules. See [Local forwarding](#local-forwarding). |

Optional settings that are omitted or `null` use their defaults rather than
inheriting values from the previous project.

### Validation

The file is rejected, before anything runs, when it contains:

- an unknown key, a second YAML document, an anchor, an alias or a custom tag;
- a value of the wrong type (`yes`/`no` are not booleans; `42` is not a name);
- more than 1 MiB;
- a mount whose host directory is the home directory or one of its ancestors,
  mounts that overlap on the host or in the guest, or a `{{…}}` template in a
  path;
- a Lima setting other than those listed above. This includes CPU, memory,
  disk, images, networks and `containerd`.

Host paths are resolved through symlinks before these checks.

[`schema.json`](schema.json) describes the format for editors. The controller
additionally checks paths, port ranges and overlapping rules.

### Fixed settings

Lima's `containerd.system` and `containerd.user` are always off; the guest uses
Docker. The controller switches them off on activation and reports any other
value as drift. A project cannot change this.

## Port forwarding

A project gets exactly the forwards it declares. The controller always appends
a rule that makes Lima ignore every other guest port, so Lima's automatic
forwarding is off.

| Declared | Result |
| --- | --- |
| `lima.portForwards` with rules | Lima forwards these host ports to the guest. |
| `lima.portForwards` empty or absent | No host → guest forwarding. |
| `reverseTunnels.forwards` with rules | The controller opens these guest → host tunnels over SSH. |
| `reverseTunnels.forwards` empty or absent | No guest → host tunnels. |

Both kinds can be combined. `guestPort` always names a port in the VM and
`hostPort` a port on the host, in both kinds of rule.

Examples: [`native.yaml`](examples/native.yaml),
[`reverse.yaml`](examples/reverse.yaml), [`none.yaml`](examples/none.yaml).

### Local forwarding

Rules under `lima.portForwards` are Lima rules. They expose a guest port on the
host.

| Field | Default | Meaning |
| --- | --- | --- |
| `guestPort` / `guestPortRange` | `1`–`65535` | Guest port, or `[first, last]`. |
| `hostPort` / `hostPortRange` | same as guest | Host port, or `[first, last]`. At least `1024`. |
| `guestIP` | `127.0.0.1` | Guest address to match. `guestIPMustBeZero: true` requires `0.0.0.0` and defaults to true for that address. |
| `hostIP` | `127.0.0.1` | Host address to listen on. Must be a loopback address. |
| `proto` | `any` | `tcp`, `udp` or `any` (both). |
| `static` | `false` | See below. |

A **dynamic** rule (`static: false`) forwards a port once a service listens on
it in the guest. A **static** rule opens its host listener when the VM starts.
Static rules must set `proto: tcp` and name a single port.

Rejected:

- guest and host ranges of different length;
- rules with overlapping protocol, address and port mappings on either side;
- a static and a dynamic rule that cover the same guest port;
- port `22` as a range endpoint;
- a rule that claims the host port Lima uses for its own SSH connection. A
  dynamic range that maps each port to itself may span that port; Lima skips it.
- Unix sockets, and Lima's `ignore` and `reverse` rule types.

Do not let a local range cover a port that a reverse tunnel listens on in the
guest. The host service would be forwarded back to the host. The controller
does not check this.

### Reverse tunnels

A reverse tunnel lets the guest reach a service on the host. The guest listens
on `127.0.0.1:guestPort`; connections go to `targetHost:hostPort` as seen from
the host.

| Field | Default | Meaning |
| --- | --- | --- |
| `guestPort` | required | Listener in the guest, `1024`–`65535`. Unique per project. |
| `hostPort` | required | Target port, `1`–`65535`. |
| `targetHost` | `127.0.0.1` | Target host: an IP address or a host name. |

All tunnels of a project share one SSH connection that the controller owns. It
is separate from Lima's connection. Only TCP is supported.

### What "ready" means for forwarding

| Rule | Ready when |
| --- | --- |
| Dynamic, no guest service on the port | Always. Reported as `waiting for guest listener`. |
| Dynamic, guest service present | Lima's host agent owns the matching host listener. |
| Static | Lima's SSH connection owns the host listener. |
| Reverse tunnel | The controller's SSH connection is alive and the guest listener exists. |

Ownership of host listeners is read with `lsof`, so a foreign process on the
same port does not count. A host port that is already taken therefore makes the
rule not ready. Activation polls for native readiness on a five-second timer. If a probe
fails, activation can fail before the timer expires.

Readiness never means the application behind a port works.

### Host loopback

By default the guest can reach services on the host's loopback interface
through `host.lima.internal`. To block this:

```yaml
lima:
  networkOpts:
    hostLoopback: false
```

This requires `vmType: vz` and Lima's default user-mode network; the controller
rejects other VM types and explicit `user-v2` networks before changing anything. Proxies on host loopback
become unreachable from the guest. Host services bound to all interfaces stay
reachable through the host's LAN address, and reverse tunnels keep working.
See Lima's [user-mode network documentation](https://lima-vm.io/docs/config/network/user/).

## Credentials

The resolver is a program you provide. The controller runs it on the host, in
the directory of the config file, with the host environment, empty stdin and no
terminal. A relative path containing `/` is resolved against the config
directory. The resolver is host code: review it before activating a project
you did not write.

Its standard output must be `KEY=value` records:

- one record per line; LF, CR and CRLF all end a line;
- blank lines, `#` comments and a leading `export ` are accepted;
- the value is everything after the first `=`, taken literally. Quotes are
  kept; nothing is expanded;
- a repeated name takes its last value;
- names must be shell identifiers. `HOME`, `BASH_ENV`, `ENV`, `ZDOTDIR`, `IFS`,
  `SHELLOPTS`, `BASHOPTS`, `UID`, `EUID`, `PPID`, `BASH_VERSINFO`, `status`,
  `pipestatus` and names starting with `LIMA_DEBIAN_CTL_` are refused;
- at most 1 MiB of valid UTF-8 without NUL bytes.

If the resolver fails or times out, its output is discarded and the credentials
in the guest stay as they were. Error messages name line numbers, never
content.

The controller writes the values, safely quoted, to
`~/.config/lima-debian-ctl/environment.sh` in the guest (mode `0600`, replaced
atomically). Login shells and `shell`/`exec` load that file. Processes that are
already running keep the values they started with.

The file is deleted by `stop`, at a clean shutdown, and at the next boot. The
controller does not put credential values in Lima's configuration, state,
process arguments or its own output. Commands you run in the guest can read
and print their environment.

With `lima.ssh.forwardAgent: true`, guest `ssh` and `git` use the host's SSH
agent through `/run/host-services/ssh-auth.sock`. No private key is copied into
the VM.

## Output

Results go to stdout, progress and errors to stderr. Text is the default;
`--json` prints one compact JSON document instead. Colour is used only on a
terminal, and not when `NO_COLOR` is set or `TERM` is `dumb`.

### `plan`

```console
$ lima-debian-ctl plan
[plan] service-a → devbox

Changes
  Project     (none) → service-a
  VM          take over the VM, edit the Lima configuration, restart the VM
  Reason      project switch or initial takeover

Configuration changes
  Mounts      - /work/b <- /src/b (ro)
              + /work/a <- /src/a (rw)
  Local ports + lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  Port policy - automatic forwarding allowed
              + undeclared ports disabled

Forwarding
  Local       1 native rule
              lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
  Reverse     guest → host: 1080
  SSH agent   enabled

Approval required before changing the VM.
```

- **Changes**: the project switch, the VM actions and the reasons. `Actions
  none` means activation would not change the VM. It can still be needed, for
  example after a change to the reverse tunnels; `status` tells.
- **Configuration changes**: only settings that differ. `-` is the instance's
  current value (gray), `+` the value the project wants (bold).
- **Forwarding**: what the project declares. It is not a health report.

### `status`

```console
$ lima-debian-ctl status
[status] service-a → devbox

  [FAIL] Ready       no
  [ok]   VM          Running
  [ok]   Mounts      configuration matches
  [--]   Local       disabled
  [FAIL] Reverse     0/1 listening
  [ok]   SSH agent   available

Needs attention
  [FAIL] project tunnels are down; run activate
  [FAIL] Guest port 1080: reverse tunnel is not listening

Next: lima-debian-ctl activate
```

`[ok]` is a successful observation, `[FAIL]` a failed one, `[--]` something
that is disabled or was not inspected. When the VM is not running, every row is
`[--]`: nothing can be observed, so nothing is reported as failed.

`Mounts` compares configuration. It does not test that the directories are
mounted in the guest. `SSH agent` is a diagnostic and does not affect `Ready`.

### `activate`, `provision`, `stop`

```console
$ lima-debian-ctl activate --yes
[activate] service-a → devbox
[protect] protecting shared VM
[stop] stopping VM
    …output of limactl…
[edit] updating project configuration
[start] starting VM
    …output of limactl…
✓ service-a activated on devbox — run 'lima-debian-ctl shell'.
```

Only the output of `limactl protect`, `stop`, `edit` and `start` is shown, with
terminal control sequences removed. Resolver output and internal guest helper
output are not streamed. `shell` and `exec` use native terminal output.
The final line is printed only on success.

### JSON documents

`plan --json` and `status --json` carry `outputVersion`, currently `6`. Keys
are camelCase. Lima settings use Lima's names. In both documents **desired** is
what the project file asks for and **current** is what the instance has now.

`plan --json`:

| Key | Content |
| --- | --- |
| `instance`, `status` | The VM and its Lima status. |
| `current` | Recorded `project` and `portForwarding.backend` (absent when nothing is recorded), and the instance's `lima` settings. |
| `desired` | `project`, `portForwarding.backend`, `reverseTunnels.forwards` and the project's `lima` settings. |
| `changes` | `restart`, `edit`, `takeover`, `confirmationRequired`, `reasons`, and `drift`: the names of the differing Lima settings. |

`status --json`:

| Key | Content |
| --- | --- |
| `project`, `instance`, `status`, `protected` | Identity and Lima status. |
| `ready`, `hint` | The readiness result and an optional diagnostic; the SSH agent can have a diagnostic even when ready. |
| `state` | The recorded activation; see [State management](../docs/state.md#the-activation-record). |
| `portForwarding.backend` | `lima` when the project has local rules, otherwise `none`. |
| `reverseTunnels` | `healthy`, and `forwards[]` with `listening`. |
| `nativeForwards` | `healthy`, and `forwards[]` with `configured`, `listening`, `state` and `guestListeners`. |
| `lima` | Each setting as `{desired, current}`; `ssh.forwardAgent` also has `available`. `drift` names the differing settings. |

`activate --json`, `stop --json` and `deactivate --json` print the activation
record. `provision --json` prints `{"project": …, "environment": …}`.

## Security limits

- The VM is shared and persistent. It does not isolate projects from each
  other: a project can leave files, processes and Docker state behind.
- Credentials are stored unencrypted on the guest disk while a project is
  active. A hard stop leaves them there until the next boot. They are deleted,
  not shredded, and VM snapshots can retain them.
- Disabling host loopback access is not network isolation.
- The guest user is in the `docker` group, which is equivalent to root in the
  guest.

## Development

```bash
just test    # gofmt, go test -race, go vet, staticcheck, provisioning inventory tests
```

All external commands go through one interface, and the tests replace it with a
fake VM. No test starts, stops or edits a real VM.

**Verification status.** UDP, range and static forwarding, and the combined
`status` probe, have automated test coverage but have not been verified on a
real VM.
