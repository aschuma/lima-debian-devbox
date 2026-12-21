# lima-debian-provision

An Ansible playbook that turns an existing Debian 13 ARM64 Lima VM into the
shared dev VM: Docker, a mise toolchain, zsh with Starship, and the guest
helpers that [`lima-debian-ctl`](../lima-debian-ctl/README.md) needs.

Run it once after creating the VM, and again when tool versions change.
Switching projects is the controller's job, not this playbook's. The
[top-level README](../README.md) shows how the parts fit together.

## Contents

- [What it expects](#what-it-expects)
- [Run](#run)
- [Settings](#settings)
- [Roles and tags](#roles-and-tags)
- [Docker](#docker)
- [Checks without a VM](#checks-without-a-vm)

## What it expects

- A running Lima instance. Default name: `devbox`. Create it from
  [`devbox-lima-template.yml`](../devbox-lima-template.yml) in the repo root.
- A user in the guest with passwordless sudo and `/usr/bin/python3`. Default
  provisioning target: `aschuma`. The template uses Lima's default account,
  which matches the host username; set `LIMA_USER` if it differs.

The playbook does not create users, change sshd or `authorized_keys`, start or
stop the VM, or mount anything. It reads the guest home and group from
`getent`, so a Lima home like `/home/aschuma.guest` is fine.

## Run

```bash
./lima-debian-provision/provision.sh --install-deps   # Ansible collections
./lima-debian-provision/provision.sh --preflight      # facts and checks only
./lima-debian-provision/provision.sh                  # apply
```

The wrapper takes the SSH config from `limactl list --json` and builds a
temporary inventory under `.runtime/`. Extra arguments go to
`ansible-playbook`, for example `--tags`, `--check --diff` or `-e`.

Applying changes the guest. Besides packages it writes `~/.zshenv`,
`~/.zshrc` and `~/.config/mise/config.toml`, and adds lines to `~/.bashrc`.
Put personal zsh settings in `~/.zshrc.local`. Starship runs with its default
prompt. A sample config is installed as `~/.config/starship.toml.example`;
copy it to `~/.config/starship.toml` to use it.

## Settings

Set these as environment variables, or in a gitignored `provision.env`
(see `provision.env.example`).

| Variable | Default | Meaning |
| --- | --- | --- |
| `LIMA_INSTANCE` | `devbox` | instance to provision |
| `LIMA_USER` | `aschuma` | existing guest user |
| `INSTALL_DOCKER` | `true` | Docker CE + Compose |
| `CONFIGURE_SHELL` | `true` | zsh, Starship, completions, login shell |
| `UPGRADE_PACKAGES` | `false` | `apt dist-upgrade` first |
| `COPY_SSH_PUBLIC_KEYS` | `true` | copy host SSH public keys to the guest |
| `SSH_PUBLIC_KEYS_REGEX` | `^id_ecdsa_.*\.pub$` | Python regex searched in each host `id_*.pub` file name |
| `SSH_PUBLIC_KEYS_DIR` | `~/.ssh` | host directory with the public keys |

## Roles and tags

The roles run in this order:

`common-tools` → `docker` → `mise` → `runtimes` → `cli-tools` → `jdks` →
`shell` → `ssh-public-keys` → `project-session` → `verify`

Preflight always runs. Tags can be rerun on their own, but later roles assume
earlier ones have been applied.

```bash
./lima-debian-provision/provision.sh --tags mise,runtimes,cli-tools,verify
```

### Tool versions

Tool versions live in `group_vars/all/tool_versions.yml`: Java, Node, Python,
GraalPy, Gradle, Maven, Kotlin, gh, aws, terraform, uv, ruff, just, Pi and
more. mise skips versions that are already installed. It does not remove tools
you drop from the list. `latest` moves; pin versions if you need
reproducibility. `MISE_GITHUB_TOKEN` from the host is passed to `mise install`
to avoid rate limits.

mise trusts only the guest home by default. For project files elsewhere:

```bash
./lima-debian-provision/provision.sh -e '{"mise_trusted_config_paths":["/home/aschuma.guest","/work"]}'
```

### JDKs for IntelliJ

`jdks` creates `~/.jdks` with symlinks `mise-<version>` to every mise-installed
JDK. IntelliJ looks there for JDKs. A justfile in that directory makes the
links. After installing another JDK, run `just -f ~/.jdks/justfile` in the
guest to refresh them.

### Guest helpers for the controller

`project-session` installs what `lima-debian-ctl` needs in the guest:

- `/usr/local/bin/lima-debian-ctl-guest`, the helper the controller calls over
  SSH,
- shell loaders that source the controller's env file,
- a systemd unit that deletes the env file at shutdown and boot.

The loaders and the helper also export
`SSH_AUTH_SOCK=/run/host-services/ssh-auth.sock` when that socket exists. The
socket is available when Lima successfully sets up agent forwarding
(`lima.ssh.forwardAgent` in `.devvm.yaml`, default off). Forwarding does not
copy private keys into the guest.

Some programs do not pass `SSH_AUTH_SOCK` on to the `ssh` they start, for
example git run by the IntelliJ remote backend. `ssh` then cannot reach the
agent and fails with `Permission denied (publickey)`, usually after `Load key
"~/.ssh/id_x": error in libcrypto` (the identity name is a link to the public
key). The role therefore also installs `/etc/ssh/ssh_config.d/lima-agent.conf`,
which sets `IdentityAgent` to the forwarded socket while it exists. While
forwarding is on, this takes precedence over `SSH_AUTH_SOCK`, so an agent
started inside the guest is not used.

The role also installs `/etc/tmpfiles.d/lima-host-services.conf`, which
creates `/run/host-services` early in the boot. Lima links the agent socket
into that directory as soon as sshd answers, but creates the directory itself
only later. Without the file, a start can be reported as degraded and the
socket can be missing.

This role is part of a full run. It can also be applied alone:

```bash
./lima-debian-provision/provision.sh --tags project-session
```

### SSH public keys

`ssh-public-keys` copies host public keys into the guest `~/.ssh` (mode
`0700`), as owner-only files (mode `0600`) so `ssh` never reports them as too
open. Private keys stay on the host. With agent forwarding on, `ssh` and
`git` in the guest use a public key to pick the matching private key from the
host agent. This keeps per-repo key selection working, such as
`core.sshCommand = ssh -i ~/.ssh/id_x -o IdentitiesOnly=yes` in a mounted
repository that the Mac shares.

Candidates are the `id_*.pub` files in `SSH_PUBLIC_KEYS_DIR`.
`SSH_PUBLIC_KEYS_REGEX` (Python `re.search` on the file name) selects among
them. All ECDSA keys except those containing `taube` or `buildanalyzer`:

```bash
SSH_PUBLIC_KEYS_REGEX='^id_ecdsa_(?!.*(taube|buildanalyzer)).*\.pub$' \
  ./lima-debian-provision/provision.sh --tags ssh-public-keys
```

A selected file whose content is not a single OpenSSH public key stops the
run before anything is copied. For each key, the role also links
`~/.ssh/id_x` → `id_x.pub` when `~/.ssh/id_x` does not exist, so `ssh -i
~/.ssh/id_x` finds the public half. Existing files there are left alone. Keys
that are no longer selected are not removed from the guest.

The private key must be loaded in the host agent (`ssh-add`), and the project
must set `lima.ssh.forwardAgent: true`.

## Docker

Docker CE is the container engine in the guest. The `docker` role installs it
as a system daemon. If Debian's `docker.io`, `containerd` or `runc` packages
are present, the role stops with a message instead of removing them.

Lima's own containerd (`containerd.user` and `containerd.system`) is not used.
The VM template switches both off, and `lima-debian-ctl activate` enforces
that on the instance. Docker does not depend on Lima's nerdctl bundle.

The user is added to the `docker` group, which is root-equivalent. Existing
sessions need a new login, or `newgrp docker`.

The Java Testcontainers smoke check uses `/var/run/docker.sock` inside the VM.
It needs neither `DOCKER_HOST` nor socket forwarding. To run it:

```bash
./lima-debian-provision/provision.sh --tags testcontainers-smoke
```

This copies `tests/testcontainers/` into the guest and runs Maven as the user.
It starts nginx through Testcontainers with Ryuk enabled, hits the mapped port,
and checks that the container is gone afterwards. It pulls images and is not
part of a normal run.

## Checks without a VM

```bash
just test       # includes the inventory tests
just lint       # shellcheck, yamllint, ansible-lint
just validate   # playbook syntax
```

To check idempotence in a real VM, repeat provisioning with the same settings.
Review any reported changes, including package upgrades or moving tool versions.
