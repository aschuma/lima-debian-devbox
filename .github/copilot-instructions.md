# Repository guidance

This repository provisions an existing Debian 13 ARM64 Lima VM and controls one
active project's mounts, credentials, and port forwarding with a Go CLI.

## Where to work

- Controller behavior/configuration: `lima-debian-ctl/`. Read its `README.md`
  before changing command semantics, environment parsing, or recovery behavior.
- Base guest setup: `lima-debian-provision/`. Read its `README.md` before changing
  packages, guest account assumptions, or provisioning tags.
- Project environment loaders and shutdown/startup cleanup:
  `lima-debian-provision/roles/project_session/`.
- Read `docs/state.md` before changing state persistence, readiness checks or
  recovery. Update it alongside changes to those contracts.
- Document the current implementation and its verification limits.

## Safety and conventions

- Run `just test` for controller or inventory changes, and `just validate`
  and `just lint` for provisioning changes. These checks do not need a VM;
  validation needs the Ansible collections from `just deps`.
- Get explicit user authorization before mutating a real VM, running a configured
  credential resolver, or installing tools or dependencies.
- Base provisioning discovers the existing user's home/group and uses Lima's
  generated SSH configuration. Preserve existing authentication and VM lifecycle.
- Activation owns the complete mount set and forwarding policy. Keep host → guest
  rules in Lima with a final catch-all ignore rule, and guest → host tunnels in
  OpenSSH. Keep instance mutation locking and fail-closed readiness checks.
- The controller runs resolvers on the host, parses literal `KEY=value` records,
  and uploads safely quoted exports over SSH stdin. Keep resolver output private
  and keep values out of logs, state JSON, Lima YAML, and process arguments.
  Stream only opted-in Lima lifecycle output as progress.
- Credential persistence on the guest disk is accepted. Keep atomic replacement,
  restrictive permissions, and guest shutdown/startup cleanup. Existing processes
  retain inherited environment values until restarted.
- The controller leaves project mise install/trust/tasks and project mise files
  to the developer. Base tool versions belong in
  `lima-debian-provision/group_vars/all/tool_versions.yml`; add corresponding
  version checks in the appropriate role defaults when adding a base tool.
- Keep Ansible changes idempotent and preserve personal shell customization
  outside the files/blocks explicitly managed by provisioning.
- Keep external controller operations behind `Runner` for deterministic tests.
  Use `limactl`/OpenSSH subprocesses; avoid an additional daemon or SSH library.
