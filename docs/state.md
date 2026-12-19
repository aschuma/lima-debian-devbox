# State management

The controller has no background process. It reads state on demand, using
whichever of the four sources below each command needs.

A recorded `phase: ready` and a running VM do not prove that a project is ready
now. Only the comparison below does.

## Contents

- [The four sources](#the-four-sources)
- [Files on the host](#files-on-the-host)
- [Configuration that affects state](#configuration-that-affects-state)
- [The activation record](#the-activation-record)
- [Phases](#phases)
- [Managed Lima settings and drift](#managed-lima-settings-and-drift)
- [Readiness](#readiness)
- [Failure and recovery](#failure-and-recovery)
- [Limits](#limits)
- [Inspecting state](#inspecting-state)

## The four sources

| Source | Read with | Tells the controller |
| --- | --- | --- |
| Project file `.devvm.yaml` | parsed by project commands other than `init` | What the project wants: the **desired** configuration. |
| Activation record `state.json` | read from the host state directory | Which project was activated, with which configuration, during which guest boot. |
| Lima metadata | `limactl list --json` | Whether the VM runs, and its **current** mounts, forwarding rules and other Lima settings. |
| Live probes | `status` batches guest observations into one SSH command and inspects host processes, listeners and the SSH control connection as needed | Boot ID, installed project environment, agent socket, listeners. |

```text
.devvm.yaml ──────────► desired configuration ─┐
state.json ───────────► recorded activation ───┤
limactl list --json ──► current VM settings ───┼──► plan / status / shell / exec
guest and host probes ► live observations ─────┘
```

The sources are read when a command runs. They are not monitored, and the
individual reads happen at slightly different moments.

## Files on the host

| Path | Content |
| --- | --- |
| `<state>/lima-debian-ctl/<instance>/state.json` | The activation record. |
| `<state>/lima-debian-ctl/<instance>/lock` | Lock file held by `activate`, `provision` and `stop`. |
| `<state>/lima-debian-ctl/<instance>/lima-before-edit.yaml` | Copy of the instance's `lima.yaml`, taken before the controller edits it. |
| `~/.lima-debian-ctl/sockets/<hash>` | Control socket of the reverse-tunnel SSH connection. |

`<state>` is `$XDG_STATE_HOME`, or `~/.local/state` when that variable is unset
or empty. For the instance `devbox` the record is normally at
`~/.local/state/lima-debian-ctl/devbox/state.json`.

Directories are created with mode `0700` and files with `0600`. The record and
the backup are written to a temporary file and renamed, so a reader never sees
a partial file. None of these files contains credential values.

In the guest, the controller keeps two files in `~/.config/lima-debian-ctl/`:
`environment.sh` (the credentials and the project marker) and `motd` (the
banner shown by `shell`).

### The lock

`activate`, `provision` and `stop` take an exclusive lock on the instance. A
second such command fails at once with "another command is changing this
instance". `plan`, `status`, `shell` and `exec` do not take the lock. The lock
does not stop `limactl` or other tools from changing the VM.

## Configuration that affects state

| Setting | Effect on state |
| --- | --- |
| `instance` in `.devvm.yaml` | Selects the state directory and the VM. Each instance has its own record, lock and socket. |
| `XDG_STATE_HOME` | Selects the state directory. The SSH socket name is derived from that directory's path. |
| `HOME` | Locates the socket directory and, without `XDG_STATE_HOME`, the state directory. |
| `project` and the directory of the config file | Identify the activation. The same project name in another checkout is a different activation. |
| Every other setting in `.devvm.yaml` | Enters the configuration hash. Any change makes the recorded activation stale. |
| `lima.portForwards` | Decides the recorded forwarding mode: `lima` with rules, `none` without. |

The **configuration hash** is a SHA-256 over the effective configuration: the
values after defaults are applied and paths are resolved. Comments, key order
and formatting do not change it. Writing a default explicitly does not change
it either. Credential values are not part of it; the resolver command is.

What a change to the project file requires:

| Changed | Needed | VM restart |
| --- | --- | --- |
| Mounts, `lima.portForwards`, `ssh.forwardAgent`, `mountInotify`, `networkOpts.hostLoopback` | `activate` | yes |
| `project`, or activating from another directory | `activate` | yes |
| Reverse tunnels, resolver command, resolver timeout | `activate` | no |
| Only the values the resolver returns | `provision` | no |

## The activation record

```json
{
  "project": "service-a",
  "root": "/Users/me/projects/service-a",
  "configHash": "5f2c…",
  "phase": "ready",
  "bootID": "813ea86b-5ba2-4c73-bdc4-f72b3d117bc2",
  "portForwarding": {"backend": "lima"},
  "hostAgentPID": 12345
}
```

| Field | Meaning |
| --- | --- |
| `project` | Name of the activated project. |
| `root` | Directory of its config file, with symlinks resolved. |
| `configHash` | Hash of the effective configuration at activation. |
| `phase` | Last lifecycle step the controller recorded. See [Phases](#phases). |
| `bootID` | Boot ID of the guest when activation completed. Omitted when no boot ID was recorded. |
| `portForwarding.backend` | Forwarding mode at activation: `lima` or `none`. |
| `hostAgentPID` | Process ID of Lima's host agent at activation. Present only with local forwarding rules. |

The same record is the `state` section of `status --json` and the result of
`activate --json` and `stop --json`.

The record does not contain the mounts, the forwarding rules or the tunnels of
the activation. Current Lima settings always come from Lima itself.

### Boot ID

Linux generates a new boot ID on every start and keeps it until shutdown
(`/proc/sys/kernel/random/boot_id`). The controller records it at activation
and compares it on later commands:

```text
VM starts                    boot A
activate service-a           record boot A
provision                    still boot A
VM stopped and started       boot B; the credentials were deleted at shutdown
status, shell, exec          recorded A ≠ observed B → run activate
```

The guest helper returns the boot ID only when the credential cleanup service
is active. If the check cannot retrieve it, the controller treats the recorded
boot as unverified.

### Host agent PID

Lima's host agent performs the local forwarding. Its process ID is read from
`ha.pid` in the instance directory. When the project has local forwarding
rules, a different PID than the recorded one means the forwarding was set up by
another agent process, and the activation is stale. The agent can restart
without the guest rebooting, so this check is independent of the boot ID.

## Phases

| Phase | Meaning |
| --- | --- |
| no record | Nothing was activated on this instance. The first `activate` takes it over. |
| `activating` | `activate` began changing the VM and has not finished. |
| `ready` | `activate` finished and all its checks passed at that time. |
| `incomplete` | `activate` failed after it began changing the VM. |
| `stopping` | `stop` began and has not finished. |
| `stopped` | `stop` finished. |

```text
(any) ──activate──► activating ──► ready
                              └──► incomplete

(recorded project) ──stop──► stopping ──► stopped
```

`provision` does not change the phase. A controller that is killed can leave
`activating` or `stopping` behind; `activate` recovers from every phase.

`stop` refuses to act when the record belongs to another project or checkout,
or when there is no record.

## Managed Lima settings and drift

The controller owns six settings of the instance. For each it compares the
**current** value from Lima with the **desired** value from the project:

| Setting | Desired value |
| --- | --- |
| `mounts` | The project's mounts, in order. |
| `portForwards` | The project's rules in order, followed by one rule that ignores all other guest ports. |
| `ssh.forwardAgent` | The project's value. |
| `mountInotify` | The project's value. |
| `networkOpts.hostLoopback` | The project's value. |
| `containerd` | Always off for both `system` and `user`. |

A setting whose current value differs is **drift**. Lists must match in content
and in order after rule normalization. `plan` and running `status` show the
difference; stopped `status` lists configuration without a text diff.

Drift appears when the project file changed, when another project was active,
or when something outside the controller edited the instance. In every case
`activate` resolves it by stopping the VM if running, writing all six settings
and starting it. Other settings of the instance are left as they are.

## Readiness

A project is ready when all of the following hold. For a running VM, `status`
prioritizes failures in this order when selecting its hint.

| # | Condition | Source |
| --- | --- | --- |
| 1 | The record's `project` and `root` match this project. | record |
| 2 | The record's `configHash` matches the project file. | record |
| 3 | The recorded forwarding mode matches the project. | record |
| 4 | The recorded phase is `ready`. | record |
| 5 | The VM is running. | Lima |
| 6 | No managed Lima setting drifts. | Lima |
| 7 | With local rules: the host agent PID matches. | host |
| 8 | The guest's boot ID matches. | guest |
| 9 | The guest helper reads this project from the environment file. | guest |
| 10 | A login shell sees this project. | guest |
| 11 | Every local forwarding rule is set up. | host, guest |
| 12 | The reverse-tunnel connection is alive and every guest listener exists. | host, guest |

One SSH command supplies the guest side of checks 8–12: the boot ID, both
project markers, agent socket availability and guest listeners. Host listener
ownership and reverse SSH liveness are checked separately.

Each command applies a subset:

| Command | Requires |
| --- | --- |
| `status` | 1–12. Exit `3` when any fails. |
| `shell`, `exec` | 1–9, and an alive reverse-tunnel connection when tunnels are configured. The guest helper checks the project again before it starts the command. |
| `provision` | 1–8 before it runs; 9 and 10 afterwards. |
| `plan` | The instance must be running or stopped. The plan considers 1 and 3–6, plus 7–8 for a running VM with local rules. It does not compare the configuration hash. |
| `activate` | None. It establishes all of them, checks 9–12, and records `ready`. |

When the VM is not running, `status` reports only that. It lists the
configured forwards as "not inspected" and does not report them as failed.

## Failure and recovery

**Before the VM is changed.** An invalid project file, a missing guest helper
on a running VM, a missing `lsof`, a declined approval or a failing resolver
end `activate` with the previous activation intact.

**After activation starts.** After the resolver and any required backup and
protection, the controller records `activating`. If a subsequent step fails,
it attempts to:

1. closes the reverse-tunnel connection;
2. removes the credentials from the guest, if the VM is running;
3. stops the VM when the project has local forwarding rules, when the instance
   still carries such rules, or when the VM's condition cannot be determined;
4. records `incomplete`.

Errors during this cleanup are reported together with the original error. The
previous project's credentials are not restored.

**Stop.** `stop` records `stopping`, closes the tunnels, removes the
credentials, stops the VM and records `stopped`. If removing the credentials
fails, the VM is still stopped, because shutdown deletes them as well; the
command then reports the failure instead of success. If closing the tunnels
fails, `stop` returns before clearing credentials or stopping the VM.

**Recovering.** Run `status` to see the cause, fix it, run `activate`. Deleting
`state.json` only removes the record: it does not stop the VM, close tunnels or
delete credentials, and the next `activate` treats the instance as not yet
taken over. Do not edit the record to force readiness.

## Limits

- Drift in `mounts` compares configuration. The controller does not verify
  that a directory is actually mounted or writable in the guest.
- A missing SSH agent socket is reported by `status` but does not make the
  project not ready, and does not fail `activate`.
- `shell` and `exec` check reverse SSH liveness, but do not inspect listeners
  or the login-shell marker before launching a command. A command can run
  while `status` reports a forwarding problem.
- Reverse tunnels are checked by connection liveness and listener presence, not
  by socket ownership.
- `plan` reports changes to the VM, not readiness. It returns "no actions"
  after a change to the reverse tunnels or the resolver, and, for projects
  without local rules, after a manual VM restart. `status` reports "not ready"
  in these cases, and `activate` fixes them.
- The plan shown for approval is not computed again after the approval and the
  resolver run.
- State is keyed by instance name. Two instances with the same name under
  different `LIMA_HOME` directories share one record.
- `plan` and `status` do not change the VM, but they create the state and
  socket directories if these are missing.

## Inspecting state

```bash
lima-debian-ctl status --json     # readiness, record, desired and current settings
lima-debian-ctl plan --json       # what activate would change
limactl list --json               # Lima's own view of the instance
cat ~/.local/state/lima-debian-ctl/devbox/state.json
```

None of these commands changes the VM or runs the resolver.
