# Lima Debian dev VM

One Debian 13 (ARM64) virtual machine on macOS, built on
[Lima](https://lima-vm.io/), that serves all your projects. Instead of one VM
per project, you switch the VM from one project to the next.

## Disclaimer

This project includes content generated with the assistance of artificial intelligence tools. Significant portions of the code, documentation, or other materials may have been created or refined using AI. While efforts have been made to review and validate all outputs, the accuracy and correctness of AI-generated content cannot be guaranteed. Users are encouraged to review and verify the code before use.

## Idea

Tools, caches and Docker images live on the VM disk. They are installed once
and stay when you switch projects. Three things belong to the active project
and are replaced on a switch:

- the host directories mounted into the VM,
- the credentials available in the VM,
- the forwarded ports.

The template starts without host mounts. The controller replaces the mount set
with the active project's directories and rejects the host home itself or any
ancestor of it.

## Parts

| Part | Purpose | When you run it |
| --- | --- | --- |
| [`devbox-lima-template.yml`](devbox-lima-template.yml) | Lima template: VM type, size, image and base settings. No provisioning. | Once, to create the VM. |
| [`lima-debian-provision/`](lima-debian-provision/README.md) | Ansible playbook: Docker, a mise toolchain, zsh, and the guest helpers the controller needs. | Once, and again when tool versions change. |
| [`lima-debian-ctl/`](lima-debian-ctl/README.md) | Go CLI, the controller: switches the VM between projects. | Every day. |

## Concepts

| Term | Meaning |
| --- | --- |
| Project | A directory with a `.devvm.yaml` that declares mounts, credentials and port forwards. |
| Activation | Making one project the VM's active project. The VM is restarted when its mounts or other Lima settings change. |
| Resolver | A program you write. It runs on the host and prints `KEY=value` lines. The controller places them in the guest; login shells load them. |
| Local forwarding | Host → guest ports, done by Lima. Only declared ports are forwarded. |
| Reverse tunnel | Guest → host port, done by the controller over SSH. |
| State | A small record on the host of which project is active. Readiness is always re-checked against the VM. |

## Documentation

| Document | Content |
| --- | --- |
| [QUICKSTART.md](QUICKSTART.md) | From nothing to a project shell. |
| [lima-debian-ctl/README.md](lima-debian-ctl/README.md) | Controller reference: commands, configuration, forwarding, credentials, output. |
| [docs/state.md](docs/state.md) | State management: what is recorded, what influences it, how readiness is decided, recovery. |
| [lima-debian-provision/README.md](lima-debian-provision/README.md) | Guest provisioning: roles, tags, settings, tool versions. |

## Development

```bash
just test       # Go tests (race, vet, staticcheck) and Python inventory tests
just lint       # shellcheck, yamllint, ansible-lint
just validate   # ansible-playbook --syntax-check
just build      # lima-debian-ctl/bin/lima-debian-ctl
```

None of these touches a VM. `just provision` and `just smoke` do.

## License

[MIT](LICENSE)
