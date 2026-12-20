# Quick start

From nothing to a shell in your project, in six steps. You need a Mac with
Apple silicon and Homebrew. Run the commands of steps 1–3
in the root of this repository.

| Step | Result | Repeat |
| --- | --- | --- |
| [1. Install host tools](#1-install-host-tools) | Lima, Go, Ansible, just | never |
| [2. Create the VM](#2-create-the-vm) | A running VM named `devbox` | never |
| [3. Provision the VM and install the CLI](#3-provision-the-vm-and-install-the-cli) | Tools in the VM, `lima-debian-ctl` on the host | when tool versions change |
| [4. Describe your project](#4-describe-your-project) | `.devvm.yaml` in the project | once per project |
| [5. Activate and work](#5-activate-and-work) | A shell in the project | daily |
| [6. Refresh, switch, stop](#6-refresh-switch-stop) | | as needed |

## 1. Install host tools

```bash
brew install lima go ansible just
```

The controller needs Lima 2.3.0 or newer; check with `limactl --version`.

## 2. Create the VM

```bash
limactl create --name devbox ./devbox-lima-template.yml
limactl start devbox
limactl list                # devbox must be Running
```

The template creates a Debian 13 VM with 6 CPUs, 16 GiB memory and a 100 GiB
disk. Edit it first if you want other sizes. It mounts nothing and forwards no
ports.

## 3. Provision the VM and install the CLI

Provisioning defaults to `aschuma`, but Lima creates a guest account matching
your host username. If yours differs, set `LIMA_USER` before running preflight
and provisioning (for example, `export LIMA_USER="$(id -un)"` with the stock
template). See [provisioning settings](lima-debian-provision/README.md#settings).

```bash
just deps                                           # Ansible collections
./lima-debian-provision/provision.sh --preflight    # checks only
./lima-debian-provision/provision.sh                # changes the VM
just install                                        # builds lima-debian-ctl
lima-debian-ctl --help
```

Provisioning installs Docker, the mise toolchain, zsh and the helpers the
controller uses in the guest. It overwrites `~/.zshenv` and `~/.zshrc` in the
guest; put your own zsh settings in `~/.zshrc.local`.

If `lima-debian-ctl` is "not found", Go's bin directory is not on your `PATH`.
`just install` prints the line to add to `~/.zshrc`.

## 4. Describe your project

```bash
cd ~/Projects/service-a
lima-debian-ctl init
```

This writes `.devvm.yaml`. A minimal file:

```yaml
schemaVersion: 2
project: service-a
instance: devbox

lima:
  mounts:
    - location: "."
      mountPoint: /work/service-a
      writable: true
```

Add what the project needs:

| Need | Add |
| --- | --- |
| Credentials as environment variables | `environment: {resolver: ["./scripts/dev-env"]}` — a program that prints `KEY=value` lines, for example by calling a password manager CLI. It cannot prompt. |
| `git` and `ssh` in the VM with your host keys | `ssh: {forwardAgent: true}` under `lima` |
| A second directory | Another entry under `lima.mounts` |
| Reach a guest service from the Mac | A rule under `lima.portForwards`, e.g. `{guestPort: 3000, hostPort: 8080, proto: tcp}` |
| Reach a Mac service from the VM | A rule under `reverseTunnels.forwards`, e.g. `{guestPort: 5432, hostPort: 5432}` |

The file holds no secrets; commit it. All options are in the
[configuration reference](lima-debian-ctl/README.md#configuration).

## 5. Activate and work

```bash
lima-debian-ctl plan        # what activate would change; changes nothing
lima-debian-ctl activate    # asks before restarting the VM
lima-debian-ctl shell       # login shell in /work/service-a
lima-debian-ctl exec -- ./gradlew test
```

The first activation replaces the VM's mounts and restarts it. Everything
running in the VM ends. Run project setup such as `mise install` inside the
shell before running commands that need it.

```bash
lima-debian-ctl status      # ready or not, and why; exit code 3 when not ready
```

## 6. Refresh, switch, stop

| Situation | Command | VM restart |
| --- | --- | --- |
| Credentials changed at their source | `lima-debian-ctl provision` | no |
| You edited `.devvm.yaml` | `lima-debian-ctl activate` | normally only for identity or managed Lima changes; see [activation](lima-debian-ctl/README.md#what-activate-does) |
| Work on another project | `cd` there, `lima-debian-ctl activate` | yes |
| Done for the day | `lima-debian-ctl stop` | stops the VM |
| Something failed | `lima-debian-ctl status`, fix the cause, `lima-debian-ctl activate` | as needed |

Processes that are already running in the VM keep the credentials they started
with until you restart them. `stop` deletes the credentials from the VM.

## Next

- [Controller reference](lima-debian-ctl/README.md)
- [State management](docs/state.md)
- [Guest provisioning](lima-debian-provision/README.md)
