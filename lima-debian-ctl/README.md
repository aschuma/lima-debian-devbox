# lima-debian-ctl

The daily CLI for one shared Lima development VM. Activating a project replaces
its mounts, credentials and forwarding policy. Tools, caches and Docker images
on the VM disk survive a project switch.

## Install

Build with Go 1.26+. Runtime: **Lima 2.3.0+**, OpenSSH; native forwarding status
also requires `ps` and `lsof` on the host. On Debian hosts install `lsof` if it
is not present. Runtime Go dependencies are `go.yaml.in/yaml/v3` and `x/sys`.
There is no controller daemon.

```bash
just install
./lima-debian-provision/provision.sh --tags project-session
```

The VM must already exist and be provisioned. The Ansible tag installs the
helper, shell loaders and shutdown cleanup service. The controller never creates
VMs or installs project mise tools.

## Commands

| Command | Effect |
| --- | --- |
| `init` | Write `.devvm.yaml`; refuse to overwrite |
| `plan` | Read-only: what `activate` would do and why; never run the resolver |
| `activate` | Apply project configuration; ask before takeover/edit/restart; `--yes` approves |
| `provision` | Refresh credentials only; no backend changes or restart |
| `status` | Project readiness, mounts, forwards, SSH agent and drift; exit `3` when not ready |
| `shell` | Project login shell with a non-secret banner |
| `exec -- CMD...` | Project command; preserve its exit status |
| `deactivate`, `stop` | Clear credentials, close custom tunnels and stop the VM |

Flags follow the command: `activate --yes --json`. Errors go to stderr.
`shell`/`exec` use native terminal output and reject `--json`.

### Output

`plan` and `status` print text by default and the full document as compact
JSON with `--json`. Scripts should use `--json`; the text is for people and may
change. `activate` prints the plan text before asking for approval.

The text reads like a diff from what the instance has now to what the project
wants. Unmarked lines stay as they are, `-` lines are removed by activation and
`+` lines are added. On a terminal, `-` lines are red and `+` lines green;
set `NO_COLOR` to turn the colour off.

```console
$ lima-debian-ctl plan
Project    - service-b
           + service-a
VM           devbox (Running)
Actions      edit the Lima configuration, restart the VM
Reasons      project switch or initial takeover
Ports        lima
Mounts     - /work/b <- /src/b (ro)
           + /work/a <- /src/a (rw)
             /work/shared <- /src/shared (ro)
Forwards   - lima  tcp host 127.0.0.1:9001 -> guest 127.0.0.1:9000
           + lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000
             lima  ignore all other guest ports
             ssh   guest:1080 -> host 127.0.0.1:1080
SSH agent  - off
           + on
Inotify      off
Loopback     on
Containerd   off
```

- `Actions` and `Reasons` say what activation does to the VM and why; these
  are not differences in settings. `Actions none` means there is nothing to do.
- `Project` and `Ports` compare the recorded project and forwarding backend.
- `Mounts`, `Forwards` (the `lima` rules), `SSH agent`, `Inotify`, `Loopback`
  and `Containerd` compare the instance's Lima settings. Lists differ when
  their content or order differs.
- `ssh` forwards are the project's custom tunnels. They are never marked: the
  tunnels of the previous activation are not recorded.

`status` has the same rows, so drift appears as the diff `plan` would show.
Instead of `Actions` and `Reasons` it has `Ready`, a `Hint` when something
needs attention, and the state of each forward:

```console
$ lima-debian-ctl status
Project      service-a
VM           devbox (Running)
Ready        yes
Ports        lima
Mounts       /work/a <- /src/a (rw)
Forwards     lima  tcp host 127.0.0.1:8080 -> guest 127.0.0.1:3000  waiting for guest listener
             lima  ignore all other guest ports
             ssh   guest:1080 -> host 127.0.0.1:1080                listening
SSH agent    forwarded
Inotify      off
Loopback     on
Containerd   off
```

`activate`, `provision`, `deactivate` and `stop` print the state record as
JSON, indented normally and compact with `--json`.

### Exit codes

| Code | Meaning |
| --- | --- |
| `0` | Success. For `status`: the project is ready |
| `1` | Error |
| `2` | Usage error |
| `3` | `status`: the project is not ready (the output says why) |
| `4` | `plan --exit-code`: activation has work to do |

`plan` exits `0` unless `--exit-code` is given. Activation has work to do when
it would start, restart, edit or take over the VM, or switch or complete the
project. `plan` does not check credentials or tunnel health, so use `status`
to test readiness:

```sh
lima-debian-ctl status >/dev/null || lima-debian-ctl activate --yes
```

`exec` returns the exit status of its command.

### JSON documents

All JSON output uses camelCase keys and one naming scheme. Configuration
sections in `plan` and `status` follow the `.devvm.yaml` structure and use
Lima's field names where Lima has them. The state record has a single form,
used for `state.json`, for the `state` section of `status` and for the
`activate`, `deactivate` and `stop` results, with the recorded backend at
`portForwarding.backend`.

`plan` and `status` carry `outputVersion`, currently `3`. It is raised whenever
a key is renamed, moved or removed:

- Version 2 replaced the flat plan document and its `previous` section, and
  renamed `wanted`/`enabled` in status to `desired`/`current`.
- Version 3 removed `portForwardPolicy`: `lima.portForwards` is now the complete
  rule list in both documents, and the health of the project's native rules
  moved from `lima.portForwards` to `nativeForwards` in status.

Both documents use the same two words for the Lima settings: **desired** is
what the project's `.devvm.yaml` asks for, **current** is what the instance has
when the command runs (not a historical snapshot). The managed settings are:

| Setting | Value |
| --- | --- |
| `mounts` | Ordered list of `{location, mountPoint, writable}` |
| `ssh.forwardAgent` | Boolean |
| `mountInotify` | Boolean |
| `networkOpts.hostLoopback` | Boolean |
| `containerd` | `{system, user}`; desired is always both false |
| `portForwards` | The instance's complete, ordered rule list, as in `lima.yaml`. Desired is the project's native rules followed by the generated catch-all ignore rule |

Lists match only when they are equal in content and order. `drift` lists the
settings whose current value differs, by the names above.

#### `plan --json`

- `instance`, `status`: the VM and its lifecycle state.
- `current`: the recorded `project` and `portForwarding.backend` (both omitted
  when nothing is recorded) and `lima` with the current settings. Custom
  tunnels are not recorded, so `current` has no `localTunnels` or
  `reverseTunnels`.
- `desired`: `project`, `portForwarding`, `localTunnels`, `reverseTunnels` and
  `lima` with the desired settings.
- `changes`: `restart`, `edit`, `takeover`, `confirmationRequired`, `reasons`
  and `drift`. When Lima settings differ, the first reason names them; the text
  form leaves that reason out because its diff shows them.

#### `status --json`

- `project`, `instance`, `status`, `protected` (as in `limactl list --json`),
  `ready`, `hint` and the recorded `state`.
- `portForwarding`, `localTunnels`, `reverseTunnels`: each tunnel section has
  `healthy` (true when all of its forwards are listening) and each forward has
  `listening`.
- `nativeForwards`: `healthy` and `forwards`, the project's native rules, each
  with `configured`, `listening`, `state` and `guestListeners`. `healthy` is
  true when every rule is configured and its forwarding is set up; a rule that
  only waits for a guest service counts as healthy. While the VM is stopped, or
  when listeners cannot be inspected, the rules are listed with state
  `not inspected`.
- `lima`: every setting of the table as a `{desired, current}` pair, so
  `lima.X.desired` equals the plan's `desired.lima.X` and `lima.X.current`
  equals its `current.lima.X`. `lima.ssh.forwardAgent` also has `available`
  (the agent socket exists in the guest). `lima.drift` lists the differing
  settings; when it is not empty the project is not ready.

`lima.mounts` compares configuration only; it does not check that the
filesystems are mounted in the guest.

Automatic discovery searches upward only for `.devvm.yaml`. `--config PATH`
may select another YAML filename. **TOML is no longer supported**; no converter
or compatibility loader is provided. Recreate existing configs using the examples.

## Configuration

```yaml
schemaVersion: 2
project: service-a
instance: devbox

portForwarding:
  backend: lima

environment:
  resolver: ["./scripts/dev-env"]
  timeoutSeconds: 60

# Our optional reverse TCP tunnel (guest listener -> host target).
reverseTunnels:
  backend: ssh
  forwards:
    - listenPort: 1080
      targetHost: 127.0.0.1
      targetPort: 1080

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
  containerd:
    system: false
    user: false
  portForwards:
    - guestPort: 3000
      hostPort: 8080
      proto: tcp
      static: false
```

Commit this file; it contains no credentials. The first mount is the shell/exec
working directory. Host paths are config-relative, absolute or `~/...`; symlinks
are resolved. Guest destinations must be clean paths beneath `/work/`. Host home
and its ancestors, overlapping mounts and Go-template expressions are rejected.
Unknown keys, scalar type coercion, extra YAML documents, anchors/aliases and
unsupported tags are also rejected. Use true/false, not YAML 1.1 yes/no booleans. Configuration is bounded to 1 MiB.

### Native attribute correspondence

Inside `lima`, names, nesting and types match the original Lima attributes.
Outside it, attributes are controller customizations. Extracting `lima` gives a
fragment, not a complete VM-creation template.

| Project path | Original Lima path | Default / restriction |
| --- | --- | --- |
| `lima.mounts[].location` | `mounts[].location` | Supported simple paths; no Go templates |
| `lima.mounts[].mountPoint` | `mounts[].mountPoint` | Required, beneath `/work/` |
| `lima.mounts[].writable` | `mounts[].writable` | false |
| `lima.ssh.forwardAgent` | `ssh.forwardAgent` | false, matching Lima (changed from legacy TOML) |
| `lima.mountInotify` | `mountInotify` | false; experimental |
| `lima.networkOpts.hostLoopback` | `networkOpts.hostLoopback` | true; false requires VZ and no user-v2 network (Lima 2.3+) |
| `lima.containerd.system`, `.user` | `containerd.system`, `.user` | Forced false even when omitted/null; true rejected |
| `lima.portForwards` | `portForwards` | Native IP/port/range/protocol/static rules only |
| Root `environment`, `portForwarding`, `localTunnels`, `reverseTunnels` | None | Controller-owned |

Native fields omitted/null use built-in defaults, not the previous project's
settings. Native `hostIP` defaults to loopback. `guestIP` defaults to loopback,
or `0.0.0.0` with `guestIPMustBeZero: true`. Lima 2.3's runtime defaults `proto`
to `any` (TCP and UDP), despite the default template's TCP comment; `static`
defaults to false. Static rules must explicitly set `proto: tcp`. CPU/memory/disk, images, networks, native env/param/provision,
additional SSH/mount-driver options and Unix socket fields are not accepted.
The controller preserves unrelated existing VM settings.

Use [`schema.json`](schema.json) for editor assistance. Files generated by `init`
include its published URL; until a release publishes it, point your editor at the
local schema. Runtime validation additionally checks paths, native range/default
semantics and overlapping mappings.

## Forwards

Choose one explicit **local** backend:

| `portForwarding.backend` | Active rules | Supported |
| --- | --- | --- |
| `lima` | `lima.portForwards` | Dynamic gRPC TCP/UDP/ranges; static individual TCP |
| `ssh` | `localTunnels.forwards` with `backend: ssh` | Individual TCP via our dedicated `ssh -L` |
| `none` | Neither | No local forwards; native auto-forward fallback still disabled |

Native and custom local forwarding cannot coexist. Populated inactive rules are
errors, not ignored alternatives. There is no automatic fallback. Reverse TCP
is independently optional through `reverseTunnels.backend: ssh` (`ssh -R`).
Omit that object or select `none` with no rules to disable it.

**No Unix socket forwarding. No UDP/ranges with custom SSH. No UDP/any or
multi-port ranges with native static forwarding.** TCP/UDP listeners bind only
loopback and must be 1024–65535. Targets may be privileged where Lima permits.
Native ranges have equal cardinality and no extra size cap; conflicting mappings
are rejected. Static and dynamic rules cannot cover the same guest port, even
with different protocols or guest IPs: Lima 2.3 suppresses dynamic forwarding
by port when a static rule covers it. Lima's special SSH-port protection remains in effect.

Examples: [`native.yaml`](examples/native.yaml) (UDP/ranges/static TCP),
[`ssh.yaml`](examples/ssh.yaml) (custom local/reverse TCP),
[`none.yaml`](examples/none.yaml) (none/reverse-only). Adjust mount paths when
copying: relative locations resolve against the copied config's directory.

Custom local alternative:

```yaml
portForwarding:
  backend: ssh
localTunnels:
  backend: ssh
  forwards:
    - listenPort: 8080
      targetHost: 127.0.0.1
      targetPort: 3000
lima:
  # Include your mounts and other native settings here too.
  portForwards: []
```

The controller writes native allow rules followed by a catch-all ignore rule;
custom/none modes write only the ignore rule. Native dynamic transport is
explicitly set to gRPC, not inherited from `LIMA_SSH_PORT_FORWARDER`. Native
static TCP uses Lima's SSH master. Custom forwarding uses a separate private
master. Status inspects socket ownership with `lsof`, including UDP; a TCP
connection to some process is not proof native forwarding owns the port.

Readiness is **not application health**. A dynamic rule without a guest service
reports `waiting for guest listener` without failing activation. Static/custom
listeners must be established, but targets need not be running. Native activation
allows a short discovery/bind settling period; occupied/missing listeners fail.
This exposure policy is not full network isolation. By default,
`host.lima.internal` still makes host loopback services reachable from the guest.
See [host loopback access](#host-loopback-access) to disable that path.

### Host loopback access

To block guest access to services on the host's loopback (`127.0.0.1`) via
`host.lima.internal` / `192.168.5.2`, set this in `.devvm.yaml`:

```yaml
lima:
  # Keep your mounts and other Lima settings here too.
  networkOpts:
    hostLoopback: false
```

This native option requires **Lima 2.3+**, **`vmType: vz`**, and **no user-v2
network**. The repo's VM template uses VZ with the default user-mode network.
The controller rejects non-VZ instances before activation changes anything;
Lima validates user-v2 incompatibility at VM startup.

Omitted/null means **true**, matching Lima's native default, not the previous
project's value. `activate` reconciles this setting with a stop/edit/start cycle
when needed; `plan` reports drift and `status` reports `lima.networkOpts.hostLoopback.desired`
and `.current`. Switching to a project that omits it re-enables
host loopback access. `provision` only refreshes credentials and does not apply
this change.

DNS, outbound connections and `limactl shell` continue to work. Host-loopback
proxies (including ones supplied by `env` or `propagateProxyEnv`) become
unreachable. **This is not full network isolation:** host services bound to
all interfaces remain reachable through the host's LAN address. Explicit reverse
SSH tunnels are independent and can still provide access to their host targets.

See Lima's [default user-mode network documentation](https://lima-vm.io/docs/config/network/user/).

## Credentials and guest sessions

The resolver runs on the host in the config directory, with inherited host env,
empty stdin and no terminal. Timeout is 1–600 seconds (default 60); cancellation
kills its process group. Output is bounded to 1 MiB, UTF-8 and NUL-free.

Records are literal `KEY=value`, separated by CR/LF/CRLF. Blank lines, comments
and a leading `export ` are accepted; duplicate keys take the last value. Quotes
are kept and nothing is interpolated. Names must be shell identifiers. Reserved:
`HOME`, `BASH_ENV`, `ENV`, `ZDOTDIR`, `IFS`, protected bash/zsh variables and the
`LIMA_DEBIAN_CTL_` prefix. Failures never echo output or replace existing credentials.

The resolver is host code: review it before activating someone else's project.

Values are safely quoted and streamed to a guest `0600` environment file using
atomic rename. Login shells and the explicit session helper load it; the helper
verifies the project marker and changes to the first mount. Existing processes
retain old credentials until restarted. SSH-agent forwarding, when explicitly
enabled, uses `/run/host-services/ssh-auth.sock`; no private keys are copied.

Systemd removes environment/banner on orderly shutdown and boot. Hard stops can
leave credentials on disk until next boot. They are not shredded; snapshots can
retain them. Resolver secrets never enter Lima YAML, cidata, backups or host state.
IntelliJ Remote Development still needs separate real-workflow verification.

## Activation, state and recovery

Activation checks the Lima version and guest prerequisites, obtains approval,
runs the resolver before disruption, backs up `lima.yaml`, protects the instance,
and then closes custom tunnels and reconciles native configuration. Project/native
changes restart the VM; custom-only rule changes need not. Matching native transport
is tied to the controlled host-agent PID and guest boot ID; a manual VM/host-agent
restart requires reactivation. Global Lima overrides that broaden effective
mounts/forwarding are treated as drift, not silently adopted.

After upload, forwarding setup and helper/login-shell verification, state becomes
ready. Failed mutations leave it incomplete, clear newly uploaded credentials,
close custom tunnels and stop the VM if native forwarding could remain exposed.
Cleanup errors are reported; previous credentials are not restored. If discovery
fails or the VM status becomes unknown during cleanup, the controller attempts
to stop it regardless of the selected backend. Last known connection metadata
is retained after readiness failure. Validation or resolver failure before
mutation leaves the old project intact.

Host state is under `${XDG_STATE_HOME:-~/.local/state}/lima-debian-ctl/<instance>/`:
`state.json`, a nonblocking mutation lock and `lima-before-edit.yaml`. Control
sockets remain under `~/.lima-debian-ctl/sockets/`. The selected backend is
recorded in state so every backend switch triggers stop/edit/start, even when
both native policies are identical. Older state without a backend requires
reactivation. State files with the earlier snake_case keys are still read and
are rewritten in the current form on the next change. A file mixing both key
styles is rejected as corrupt; delete `state.json` and run `activate`. An older
controller reading the current form finds no config hash or backend and
requires `activate`, which restarts the VM. Config hashes are normalized;
comments/formatting do not change readiness. State contains no credential values.

## Tests

```bash
just test
```

Tests use fake Lima/SSH/host socket observations and real local shell subprocesses.
The new native UDP/range/static behavior has **not been smoke-tested on a real VM**.
Such tests start/stop/edit the VM and require separate approval. Design/source notes:
[`lima-yaml-project-config.md`](../docs/research/lima-yaml-project-config.md).
