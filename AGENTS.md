# omni-infra-provider-bare-metal — agent guide

This is the ever-growing knowledge base for the project.
Maintain it as you go: whenever you learn something durable about how this repo works, add it here.
It is not append-only, so fix or delete anything that becomes wrong or outdated.
The goal is for this file to keep growing and keep getting more correct over time.
Only capture timeless, project-general knowledge here, never in-flight work or an individual's local setup.

Markdown note: this file is linted (`markdownlint` with the `sentences-per-line` rule), so keep one sentence per line and the first line as the single top-level heading.

`CLAUDE.md` and `GEMINI.md` just import this file, so this is the one place to edit.

## What this repo is

This repo is the Omni bare-metal infra provider ("BM provider"), a static infrastructure provider that bridges Omni to physical machines.
It PXE-boots bare-metal machines into Talos "agent mode", registers them with Omni, drives their BMCs for power control, wipes disks, and hands machines off to be installed and joined to clusters.
It is the automated alternative to manually registering a bare-metal machine (Matchbox or a downloaded ISO).

Infra providers come in two flavors.
Dynamic (also called provisioning) providers create and destroy machines on some infrastructure, while a static provider works with a fixed pool of machines.
This is currently the only static provider, and bare metal makes that unlikely to change, since the machines exist regardless of the provider.

It is the successor of Sidero Metal, which is in maintenance mode, and all new bare-metal work happens here.
Unlike Sidero Metal, which was built on Kubernetes Cluster API, this provider depends on Omni.

## The cast and who publishes/consumes what

- Omni is the control plane.
  It owns cluster state, machine acceptance, SideroLink, and config generation.
  The provider authenticates to it with a service account key and reads/writes `infra.*` resources.
- The BM provider (this repo) runs the PXE stack (DHCP proxy, TFTP, iPXE HTTP), the BMC control (IPMI/Redfish/API), and the COSI controllers, and it drives the agent over a reverse tunnel.
- `talos-metal-agent` ("agent mode") is a daemon that runs inside Talos booted in agent mode on the machine.
  It dials the provider and exposes a small gRPC API.
- Talos Linux is the OS, and it has a dedicated "agent mode" boot path.
- The Image Factory builds and serves boot assets for a given Talos version plus schematic (extension set plus kernel args).
- `siderolabs/extensions` is the source and catalog of Talos system extensions, including `guest-agents/metal-agent`, which packages the agent binary.

## Agent mode and why it exists

Agent mode is a special Talos boot mode where Talos does not boot any on-disk install, connects to Omni over SideroLink, and runs the metal-agent extension, all before the machine is installed or joined to a cluster.

It exists so Omni and the provider get a foothold on a physical machine before any cluster config or install exists, and without the provider needing inbound network access to the machine.
The agent solves reachability by dialing out from the machine to the provider and opening a reverse gRPC tunnel (`github.com/jhump/grpctunnel`), so the provider can invoke RPCs on the machine over that single outbound connection.
Routing to a specific machine uses an affinity key equal to the machine UUID carried in gRPC metadata.

The agent exposes five RPCs (`talos-metal-agent/api/agent/agent.proto`): `Hello`, `GetPowerManagement`, `SetPowerManagement`, `Reboot`, and `WipeDisks`.
The power-management RPCs let the agent bootstrap out-of-band BMC access from inside the OS (read the local BMC IP, create an IPMI user), so the provider gains standalone IPMI/Redfish control that survives even when the agent is not running.

## The two boot paths

The iPXE handler (`internal/provider/ipxe/handler.go`, `bootIntoAgentMode`) chooses between two paths based on `--use-local-boot-assets`.

The image factory path is the production default.
The provider asks Omni for the boot asset (`internal/provider/installationmedia/client.go`, `SchematicIPXEURL` with `agentMode=true`), forcing the agent-mode Talos version and a fixed extension set of firmware extensions plus `siderolabs/metal-agent` with no version.
Omni ensures the schematic on whichever factory it is configured with and hands back a self-contained iPXE URL, so the factory address and any credentials it needs come from Omni rather than from provider flags.
The factory resolves `siderolabs/metal-agent` against its per-Talos-version official-extensions catalog and errors if the extension is not published for that Talos version.
The agent-mode Talos version is `--agent-mode-talos-version` when set, otherwise the `TalosVersion` Omni labels with `omni.sidero.dev/default-version` (its own default), falling back to the Omni client library's `DefaultTalosVersion` for an Omni that labels none.
The resolved version is reused for 15 minutes, so a new Omni default reaches agent mode without a provider release.
So the agent version served this way is whatever the extensions catalog pins for that Talos version, and advancing it means getting the agent-mode Talos version onto one whose catalog pins the desired agent version, by waiting for Omni's default to reach it or by setting the flag.

The factory's official-extensions catalog is architecture-independent, since the factory fetches the extension manifest with a hardcoded amd64 platform, so the same extension list resolves for every target architecture.
The architecture-specific step is pulling each extension image for the requested platform, which fails loudly rather than silently skipping when an extension has no variant for that architecture.
The `agentModeExtensions` list is therefore served as-is for arm64 and agent mode boots there without change, even though the list is x86-oriented.
Two of its entries, `siderolabs/i915-ucode` and `siderolabs/amdgpu-firmware`, are stale names that no longer appear in the catalog and only keep working because the factory rewrites them through its own extension-name alias map.
The set is therefore chosen per architecture (`agentModeExtensionsForArch`), and arm64 gets its own much shorter list of just the agent and the Realtek firmware.
Every firmware extension in the amd64 list is for hardware that does not appear on an arm64 board: Intel and AMD CPU microcode, Intel integrated graphics microcode, AMD GPU firmware, and the firmware for server network cards.
The factory publishes arm64 variants of all of them, but those either carry the x86 payloads verbatim or are near empty shells, so on arm64 they would be transferred on every netboot for nothing.
Dropping them takes an arm64 agent-mode initramfs from about 119 MB to about 88 MB, a quarter of its size, and most of that is the CPU microcode, which the factory prepends to the initramfs as an uncompressed early cpio archive of about 17 MB.

The arm64 list is deliberately narrower than an arm64 server might need, since this provider's arm64 target is single board computers: an Ampere class machine with a Chelsio or QLogic card would not get its network firmware from agent mode.
Widening it back out is a matter of adding entries to `agentModeExtensionsArm64`.

The local boot-assets path is for dev and airgap and is enabled by `--use-local-boot-assets`.
The boot-assets image is baked into the provider image at `/assets` at build time, pinned in `.kres.yaml` as a `copyFrom` stage and copied in the generated `Dockerfile`.
The assets are read from the directory given by `--boot-assets-path`, which defaults to `/assets`, so a containerized run serves the baked-in files and a native run points the flag at any directory.
At startup the directory is validated: at least one architecture must have a complete and usable set of assets or the provider refuses to start, and architectures with incomplete assets are logged as unbootable.
Important: when `--use-local-boot-assets` is set, `--agent-mode-talos-version` has no effect, because the agent binary comes from the baked-in initramfs, not the factory.
When debugging "my agent fix did not take", first check the provider version and whether local assets are in use.

## Machine lifecycle

The heart of the lifecycle is `machine.RequiredBootMode` (`internal/provider/machine/machine.go`), which resolves to one of three boot modes: `agent-pxe` (PXE into agent mode), `talos-pxe` (PXE into Talos to install), and `talos-disk` (boot the installed system from disk).

1. The provider starts, authenticates to Omni, patches iPXE binaries, and starts the COSI runtime, TFTP (69), DHCP proxy (67 and 4011), and the API server (default 50042).
2. An unknown machine network-boots.
   The DHCP proxy (it does not replace the site DHCP, it only answers PXE clients) points it at the provider's TFTP, which chainloads iPXE, which fetches the boot script, and the provider serves the agent-mode boot.
3. Talos boots agent mode, connects SideroLink to Omni (appearing as a pending `InfraMachine`), and the agent opens its reverse tunnel.
   The machine shows up in Omni's pending list.
4. On acceptance, unless BMC credentials were supplied manually, the provider discovers and provisions them via the agent, then wipes all disks and powers the machine off, leaving it a ready pool member.
   Concretely, the provider asks the agent for power management information (the agent reads the BMC address from inside the OS), generates IPMI credentials, and has the agent create the IPMI user.
   Acceptance is destructive by design.
5. On allocation to a cluster, the provider powers the machine on with a one-time PXE boot into Talos (non-agent), serving a Talos schematic built from the cluster's Talos version, extensions, and kernel args.
   Talos boots maintenance mode, and Omni drives the install to disk and the reboot into the installed system without the provider's involvement, after which the machine joins the cluster.
6. In steady state the machine runs the installed Talos from disk, whether by its own firmware boot order or because the provider hands it off to disk on a PXE request, so it just serves in the cluster until something changes.
7. On deprovision (cluster destroy or scale-down, which look identical from the machine's side) teardown happens in two phases.
   First Omni resets the machine, which removes the machine config but leaves Talos on disk, and the machine reboots into maintenance mode from that on-disk Talos.
   Then the provider does its stronger reset: it reboots the machine one time into agent mode (the only mode where a wipe can run), wipes Talos off the disk entirely, marks the machine ready to use, and powers it off, returning it to the pool as if fresh.
   The provider can afford to erase Talos from disk because it can always PXE-boot the machine again, so PXE is effectively a permanent recovery medium.

## Boot, install, and power decisions

A few high-level facts explain how the provider drives a machine.
The exact predicates live in `internal/provider/machine`, so treat this as the intent and read the code for the precise conditions.

- The provider decides whether a machine is installed from a wipe-aware count of Talos install events, never by reading the disk.
  Omni counts install events, and each wipe remembers the count at wipe time, so a machine counts as installed only once an install event arrives after its most recent wipe.
  This is how the provider can trust that a freshly wiped machine is not installed without ever inspecting its disk.
- A machine becomes ready to use, and eligible for cluster config, once it has power management configured and no pending wipe.
- The boot decision picks one of three outcomes for a machine that asks the provider what to boot: agent mode, maintenance Talos to be installed, or its own disk.
  Boot from disk is served as an explicit hand-off, where the provider tells the machine to move on to its next boot device instead of booting it over the network, so the machine's firmware boot order does not have to put disk first.
  Disk-first is recommended and is what the emulated tests and `talosctl cluster create` use, since then an installed machine boots without even consulting the provider, but network-first works too because the provider hands off to disk explicitly.
- The provider only changes what a machine boots by setting a one-time network-boot flag over the BMC right before a power-on or reboot, which it needs when switching a machine into agent mode to wipe it or into maintenance Talos to install.
- Power follows work: the provider keeps a machine on while it is allocated, installed, or waiting to be wiped, and otherwise honors the configured preferred power state, which defaults to off.
  Idle machines default to off because the provider can power one on the instant a cluster needs it, so there is no reason to keep it running.

## Provider internals

- Provider to Omni: COSI runtime over gRPC, authed via `OMNI_SERVICE_ACCOUNT_KEY`, watching and writing `infra.*` resources.
- Provider to agent: reverse gRPC tunnel on the API port, affinity-routed by machine UUID (`internal/provider/agent`).
- Provider to machines: DHCP proxy (`pkg/dhcp`), TFTP (`pkg/tftp`), iPXE binary patching and script and file serving (`pkg/ipxe`), the Talos machine config server (`pkg/config`), and the boot decisions behind the iPXE boot script (`internal/provider/ipxe`).
- Provider to Image Factory: none directly, since `internal/provider/installationmedia` goes through the Omni client to ensure the boot asset and get the iPXE URL back.
- Provider to BMC: IPMI, Redfish, or API backends behind one `Client` interface (`internal/provider/bmc`), with `bmc/pxe` holding the BIOS/UEFI PXE-boot abstraction.
  The backend is chosen per machine: the API backend if the machine has an API power management config, otherwise Redfish when enabled and probed as available (cached per machine and address), otherwise IPMI.
  A Redfish service can expose several systems (for example an emulator fronting several machines), so the Redfish client operates on the one whose UUID matches the machine ID (the SMBIOS UUID Talos reports), and fails when none matches.

The COSI controllers live in `internal/provider/controllers` and their internal resources in `internal/provider/resources`.
The main ones are `MachineStatusController` (polls BMC power state), `BMCConfigurationController` (provisions IPMI creds via the agent), `PowerOperationController` (issues BMC power commands), `RebootStatusController` (reboots and one-time PXE), `WipeStatusController` (drives `WipeDisks`), and `InfraMachineStatusController` (syncs state up to Omni).

## Public PXE packages

`pkg/dhcp`, `pkg/tftp`, `pkg/ipxe` and `pkg/config` are a library shared with booter, which imports them, so a fix to the PXE stack lands here once and booter picks it up with a dependency bump.
They hold the DHCP proxy, the TFTP server, the iPXE binary patching, the HTTP handlers for the iPXE scripts and the patched files, and the Talos machine config server with its `talos.config` kernel argument, together with the file names and URL paths the DHCP replies, the init script and the kernel argument point at.
Each consumer only supplies the boot decision behind the iPXE boot script and the machine config to serve.
Keep them free of Omni, COSI and provider concepts: boot decisions, gRPC, TLS and local boot assets stay in `internal/`.
Export only what a consumer uses in production code, and reach anything else from tests through `export_test.go`.

The iPXE binaries are not part of the library: `pkg/ipxe.PatchBinaries` takes them as an `fs.FS`, and each consumer embeds its own copy from the iPXE image it pins in its `.kres.yaml` (here `internal/provider/ipxe.Binaries`).
The library cannot embed them itself, because they are git-ignored, so the module that other projects download does not contain them.

## Omni integration and state

The provider connects to Omni through the Omni client API, authenticating with the service account key created by `omnictl infraprovider create <id>` (an infra provider identity is a service account under the hood).
Through that client it obtains a COSI `state.State` backed by Omni over gRPC, with resources marshaled as protobuf (cosi-runtime supports state over gRPC, and the client wraps the gRPC state client into a regular COSI state).
The provider then builds its own COSI runtime on top of that remote state and registers its own resource types and controllers, following the same controller/reconciliation pattern as Omni itself.
Consequently the provider's internal store lives in Omni's state store (etcd), not locally, and the provider is stateless on disk.

An infra provider interacts with two namespaces.
`infra-provider` is the shared namespace through which Omni and providers communicate, and providers have limited access there.
`infra-provider:<id>` is the provider-specific namespace where the provider has full access, and this provider's internal resources live there (`<id>` defaults to `bare-metal` but is configurable).

Dynamic providers are usually built on the provider SDK in `omni/client/pkg/infra`, implementing a `Provisioner` and letting `infra.NewProvider` run the machine request provisioning loop.
This provider does not use that loop, since it provisions nothing.
It builds its own runtime and controllers and reuses only pieces of the SDK, such as the provider health status controller and the `infra` resource types.

## Key config and flags

Flags live in `cmd/provider/main.go`.
The most relevant for this repo's work:

- `--use-local-boot-assets` serves local boot assets instead of the factory.
- `--boot-assets-path` sets the directory the local boot assets are read from, defaulting to the `/assets` baked into the provider image.
- `--agent-mode-talos-version` overrides the Talos version used for factory agent-mode schematics, which otherwise follows Omni's default, and it has no effect under `--use-local-boot-assets`.
- `--secure-boot-enabled` serves a UKI, requires UEFI PXE mode, and rules out local boot assets.
- `--boot-from-disk-method` picks how an installed machine boots from disk (`ipxe-exit`, `http-404`, or `ipxe-sanboot`), for firmware that handles the iPXE exit path differently.
- `--allow-machines-without-bmc` accepts machines that have no BMC at all, see the section below.
- `--always-netboot` never hands an installed machine off to its disk and serves it Talos over the network on every boot instead.
- `--rpi-firmware-path` points at the Raspberry Pi boot files to serve over TFTP, see the section below.
- The `--redfish-*` and `--ipmi-*` flags tune BMC behavior.
- `--agent-test-mode` boots the agent with API-based power management for QEMU test machines, and requires `--api-power-mgmt-state-dir`, which is where that address is read from.
  The provider rejects the two apart at startup, because otherwise the mismatch only surfaces once Omni accepts a machine, as a `BMCConfigurationController` reconcile error naming an empty path.
  Carrying this flag over to real hardware is the way that happens: such an agent never configures IPMI.
- The `--tls-*` flags choose between ephemeral auto-generated certs and persistent operator-supplied certs.

## What the DHCP proxy has to put in a reply

A PXE client is much stricter about a proxy reply than the minimum that makes a packet parse, and every one of these was learned by a machine that was offered a boot file and then silently never fetched it.

The reply needs a server identifier (option 54), which RFC 2131 requires in a DHCPOFFER and a DHCPACK alike, set to the provider's own address.
Setting it does not make the reply look like a real address offer: what marks it as a proxy reply is the empty yiaddr.
It is four bytes wide, so it is left out entirely for an IPv6 advertise address, which only the URL-based firmware types can be reached over anyway.

The reply also needs vendor specific information (option 43) saying what to do next, because a reply carrying the `PXEClient` class identifier is a PXE boot server reply and strict firmware, notably EDK2 based UEFI, discards one that describes nothing.
Discovery control (sub-option 6) bit 3 means "boot the file named in this reply and go no further", which is exactly what this provider wants, and the discovery bits are deliberately left clear so a client that ignores it still has the boot server discovery fallback on port 4011.
Only the three plain-TFTP firmware types get this: the iPXE and HTTP boot ones read the boot file name straight out of the options, and a Raspberry Pi gets its own boot menu instead.

`dhcpv4.Options.ToBytes` deliberately omits the End option, so any sub-option space built with it has to be terminated by hand.

`--ipxe-snponly-macs` serves an alternative amd64 binary, named `snponly.efi` but built as iPXE's `mnp.efi`, to the listed UEFI x86 machines only, and every other machine keeps `snp.efi`.
It exists for firmware which hangs when iPXE disconnects its network drivers, which `mnp.efi` never does.
The provider image ships it at `/snponly.efi`, the default of `--ipxe-snponly-path`, built by the `snponly` custom step in `.kres.yaml`.
That step's `siderolabs/pkgs` commit and iPXE revision should follow the iPXE image pinned in `.kres.yaml`.

## Machines without a BMC

Some machines have no IPMI and no Redfish at all, so there is nothing to talk to out of band.
Such a machine is recorded as manually powered (`BMCConfigurationSpec.Manual`) rather than rejected, which is what lets it become ready to use instead of being pinned to agent mode forever.
`--allow-machines-without-bmc` controls this, and unlike upstream it defaults to on, because this fork exists for machines that have no BMC and none of them would work without it.

How such a machine announces itself is worth knowing, because it is not what it looks like.
The agent has no way to say "there is nothing here": outside test mode `GetPowerManagement` only ever returns with the IPMI field filled in, so a machine with no BMC surfaces as the agent failing to open `/dev/ipmi0` and turning that into an `Internal` gRPC error, `error creating ipmi client: failed to create IPMI client: ipmi dev file not opened`.
The provider therefore recognizes that error, and the empty response it also accepts is something no released agent actually sends.

Two things have to hold for a failure to count as no BMC, and each rules out a different way of being wrong, because recording a machine as manually powered is sticky: the result short-circuits every later reconcile, so the test errs towards retrying.
The status code must be `Internal`, which is what the agent returns for its own failures, since transport trouble arrives as `Unavailable`, `DeadlineExceeded` or `Canceled` and a machine must never lose its BMC to a blip.
The message must mention IPMI, which keeps the agent's later steps out: failing to read the BMC's address is also `Internal`, but it means the machine does have a BMC that something else went wrong with.
Only the subsystem name is matched, never a particular wording, so rewording the failure upstream does not silently stop this working.
There is no better signal available, as nothing structured about "this machine has no BMC" crosses the gRPC boundary.

BMC clients report capabilities (`bmc.Capabilities`), and callers check them before issuing an operation instead of calling and handling the failure.
The manual client supports nothing, so the provider never reads such a machine's power state, powers it on or off, or sets a one-time boot device, and its power state is instead inferred from whether its agent answers.
An unreachable agent is not taken as proof the machine is off, since it may be running Talos without the agent.

Reboots resolve over the first channel that can carry them: the BMC when the machine has one, otherwise the agent, which only works while the machine runs in agent mode.
A machine with neither is left alone for a human to power-cycle, and the controller decides that once and stops rather than retrying in a loop.
Because a one-time boot device cannot be set for these machines, they must be configured to network boot first, which is what keeps the provider in control of what they boot.

The natural companion is `--always-netboot`, which stops the provider from ever handing an installed machine off to its disk and serves it the cluster's Talos version over the network on every boot instead.
It exists for machines whose firmware cannot boot the installed system, such as a Raspberry Pi, whose installed disk lacks the board's bootloader because Omni installs Talos without a board overlay.
The disk still holds the machine's state, and only the kernel and initramfs come from the provider, which works because Talos ignores the `talos.config` kernel argument once a machine config exists in STATE.
The cost is that the provider becomes a hard dependency of every boot, so while it is down a machine that reboots does not come back up.
A rejected machine is still handed off to its disk under this flag, as a rejected machine is meant to be left alone.

## Raspberry Pi network boot

A Raspberry Pi does not network boot the way a PC does, so it takes an extra stage before the normal flow applies.
Its on-board bootloader speaks just enough ProxyDHCP to find a TFTP server, fetches a fixed set of files by name, and runs the kernel `config.txt` names, which here is U-Boot.
Only then does the board make an ordinary PXE request, advertising `UBOOT_ARM64`, which the DHCP proxy already answers with `snp-arm64.efi`, and from there everything behaves like any other arm64 machine.

The first stage needs three things the rest of the provider does not.
The DHCP proxy has to recognize the board, which it does by the OUI of its MAC address, because the Pi bootloader reports DHCP architecture 0, the same a legacy x86 BIOS reports, and a vendor class that real x86 PXE clients also send, so anything else would break x86 BIOS PXE booting.
A Pi booting over a USB network adapter is therefore not recognized.
The offer must carry the string `Raspberry Pi Boot` in its vendor specific information, encoded as the PXE boot menu dnsmasq emits for `pxe-service=0,"Raspberry Pi Boot"`, or the bootloader ignores the offer.
The TFTP server has to tolerate the per-board directory the bootloader prefixes every request with, which is either its eight hex digit serial number or its MAC address, and which is matched narrowly so it cannot swallow a real path such as `arm64/snp.efi`.

The boot files themselves are not shipped with the provider, since the GPU firmware is proprietary Broadcom code under the Raspberry Pi license rather than MPL-2.0.
The operator populates a directory and points `--rpi-firmware-path` at it, and `hack/rpi` holds a `config.txt` to start from and a note on where each file comes from.
Startup fails when a required file is missing, so a directory that would leave a board hanging is caught up front rather than when a board first tries to boot and silently hangs.

When the flag is not given at all, the DHCP proxy recognises a board and then deliberately does not answer it, warning once per board and naming the flag.
The reason is that a Raspberry Pi boot offer is a promise to serve a fixed set of files, so making it with nothing behind it leaves the board looping on TFTP fetches that all miss, and the only trace is a run of `file not found` naming files nothing else in the provider mentions.
Declining to answer is not a worse outcome for the board, which would not have booted either way, and it is a much better one for whoever reads the log.

Only the Raspberry Pi 4 and CM4 are supported.
A Pi 3 additionally needs `bootcode.bin`, which on a Pi 4 lives in the on-board EEPROM.
A Pi also needs `--always-netboot`, because Omni installs Talos without a board overlay, so the installed disk has no bootloader the Pi firmware can start.

## Development and testing

Bare-metal machines can be emulated with QEMU for development and integration testing.
The `qemu-up` command in this repo uses the Talos provision library to create PXE-bootable QEMU machines with blank disks, the same machinery behind `talosctl cluster create`.
Each machine's launcher process serves a small per-machine HTTP power API (power on and off, reboot, one-time PXE boot, status), and its address is recorded in the machine's launch config file under the provisioner state directory.
There are two ways for the provider to power-control the emulated machines, and the virtual BMC mode is the one CI uses.

With `qemu-up --virtual-bmc`, each machine gets a real emulated IPMI BMC, hosted in-process by `qemu-up`, which stays running as the BMC supervisor after creating the machines.
Each BMC serves IPMI-over-LAN on an OS-assigned loopback port and maps power and boot operations onto the launcher's HTTP power API, so the provider drives its production IPMI path with no test-specific flags.
On linux/amd64 the machine also gets an in-band IPMI device (`/dev/ipmi0`) through the QEMU KCS device, so the agent discovers the BMC and creates the IPMI user as it does on physical hardware.
On other platforms the BMC is LAN-only, and the machines are registered with the seeded admin credentials (`--virtual-bmc-username` and `--virtual-bmc-password`).
A machine set created with `--virtual-bmc` cannot be re-attached by a fresh `qemu-up`, because the BMCs only ever lived in the previous process, so destroy and recreate the set instead.

The older alternative is agent test mode: the provider is run with `--agent-test-mode` and with `--api-power-mgmt-state-dir` pointing at the provisioner state directory.
In agent test mode the provider boots agents with the test-mode kernel argument, the agent reports API-based power management instead of configuring IPMI, and the provider looks up each machine's power API address in the state directory by node UUID, with the API-backed BMC client standing in for IPMI or Redfish.

The provider and `qemu-up` also run natively outside docker.
A fresh clone needs `make fetch-source-assets` once before any native Go build, because the iPXE binaries referenced by `go:embed` are not committed, and `go build ./...` fails with a missing-embed-file error without them.
Some UEFI PXE firmware, notably EDK2 in QEMU, rejects ProxyDHCP offers; `qemu-up --pxe-boot-via-dhcpd` makes the provisioner's own DHCP server hand out the boot file directly, chosen by machine firmware and architecture.
That option applies only when the machines are created, so destroy and recreate an existing set to change it.

`hack/test/integration.sh` wires this together end to end: it builds the provider image, brings up emulated machines with `qemu-up --virtual-bmc` (left running in the background to host the BMCs), starts Vault and Omni in containers, creates the infra provider with `omnictl infraprovider create`, runs the provider against the emulated BMCs over IPMI, and then runs Omni's integration test suite against the whole stack.
It runs in CI through the `run-integration-test` make target.
The virtual BMC and agent test mode are development-only features, so they are intentionally not part of the public documentation.

## Generated files and rekres

Many files are generated by kres and must not be hand-edited, among them `Dockerfile`, `Makefile`, `.dockerignore`, `.gitignore`, `.golangci.yml`, and `lefthook.yml`.
The list is not exhaustive, and a kres-generated file identifies itself with a generated-file comment near its top.
To change them, edit `.kres.yaml` and run `make rekres`.
`make rekres` pulls `ghcr.io/siderolabs/kres:latest`, so a newer kres than last-generated brings tooling churn, which is expected in a bump-deps or rekres commit.

## GitHub workflows

kres also generates GitHub workflows, but this fork does not use them and they have been deleted.
Every one of them only works inside the Sidero Labs infrastructure: the CI job wants a self-hosted runner group, a buildkit endpoint on their internal network, and a sops key to decrypt a secrets file, and the notification workflows post to their Slack.
The encrypted `.secrets.yaml` those jobs read is deleted too, along with the `.sops.yaml` that configured it.
Unlike workflow generation, sops generation can be turned off, and it has been: `common.SOPS` and the `ghaction.sops` setting of the `run-integration-test` step in `.kres.yaml` are both `false`, which is what stops kres emitting the decryption steps.
Both are needed, as disabling either one alone still leaves some of them behind.
Five hand-written workflows replace them, and they split publishing from checking.

`docker-image.yaml` builds the provider image through the same `make image-provider` target on a stock GitHub runner and pushes it to the repository owner's namespace on GHCR.
It runs on commits landing on `main`, on pushes of a `v*` version tag, plus a manual trigger, so nothing is ever published from an unmerged branch.
It is also callable through `workflow_call` with a `ref` input, which is how `upstream-release.yaml` builds a tag it has just created.
The image tag itself is never set by the workflow: it comes from the Makefile's `TAG`, `git describe --tag --always --dirty --match v[0-9]\*`, the same derivation upstream's own (deleted) CI workflow used, so a build at a version tag yields an image tagged with exactly that version (for example `v0.12.0`), and a plain commit to `main` yields the `v0.12.0-7-g63cc659`-style describe output.

That last part only holds while the repository carries tags, which is not automatic on a fork.
Forking on GitHub copies no tags, so this fork had none, `git describe` fell back to `--always`, and every image it published up to that point was tagged with a bare commit SHA rather than a version.
`upstream-release.yaml` is what puts a version tag on the fork, so the describe output becomes a version once it has run for the first time.

`pull-request.yaml` is the check side and publishes nothing.
It runs `make unit-tests`, and only if those pass does it build the image, for amd64 and with `PUSH=false`, so the image is proven to still build and then thrown away.
The build waits on the tests because building the image is by far the slower half, and there is no point spending it on a change whose tests already fail.

`upstream-sync.yaml` merges upstream into this fork weekly and opens a pull request, never merging anything itself.
It skips while an earlier sync pull request is still open, so syncs do not stack.
GitHub does not run workflows on a pull request opened with `GITHUB_TOKEN`, so a sync pull request arrives with no checks on it, and closing and reopening it is what runs them.
Read every sync rather than merging it on sight: this fork diverges in ways an upstream change can invalidate with no textual conflict at all, the clearest being the arm64 agent-mode extension list, which an extension added upstream will never reach.

`upstream-release.yaml` cuts a release here whenever upstream cuts one, and redoes it whenever `main` moves on afterwards.
This fork does not version independently, so a release is named after the upstream release it corresponds to, and upstream `v0.13.0` becomes `v0.13.0` here.
The tag points at this fork's `main` rather than at upstream's release commit, so it covers upstream's release plus what this fork adds, and it is therefore a different commit than upstream's tag of the same name.
It is only created once `main` actually contains the upstream release commit, which is checked with `git merge-base --is-ancestor`, so the release waits for a human to merge the sync pull request instead of naming itself after code the fork does not have.

Because the tag tracks `main` rather than a fixed commit, a release here is mutable: it always names the newest `main` carrying the corresponding upstream release, not the state of `main` on the day upstream cut it.
Redoing one moves the tag with `git tag --force` and replaces the image under that tag, so anyone who pulled the version earlier gets different bits under the same name, which is the deliberate trade for a release that does not go stale as the fork adds to it.
The commit a release currently names is written into its notes, so pinning to that commit's own image tag is the way to get bits that do not change.

The redo is triggered by `workflow_run` on `docker-image.yaml` completing on `main`, rather than by the push itself, so the image for the commit already exists by the time the release wants it.
It is then reused rather than rebuilt: `docker buildx imagetools create` copies the index from the `git describe` tag `main` published onto the version tag, which within one repository transfers no layer and carries every architecture along.
That `describe` name has to be read before the tag moves, or it would resolve to the version itself.
It is the Makefile's derivation of `IMAGE_TAG` minus `--dirty`, which git rejects outright alongside a commit-ish, and which changes no output for the always-clean checkout an Actions runner has.
A reusable workflow called from a workflow raises no `workflow_run` event of its own, so the release's own image build cannot re-trigger the release; even if that changed, the next run would find the tag already on `main` and stop.

The image is otherwise built by calling `docker-image.yaml` at the new tag rather than by letting the tag push trigger it, because a tag pushed with `GITHUB_TOKEN` starts no workflow run, and building before publishing keeps a release from ever pointing at an image that does not exist.
A release counts as finished only when the tag, the image and the GitHub release all name the same commit, and all three are checked rather than just the tag.
That is what lets a rerun finish a release whose image build or publish step failed, instead of seeing the tag in place and reporting nothing to do.

`cleanup-images.yaml` prunes the container registry weekly, running `hack/prune-images.sh`.
Every commit to `main` publishes an image, so without it the registry grows without bound.
It keeps every release, the ten most recent builds, and deletes the rest.

Pruning these images is not the usual "delete whatever is untagged", and doing that would corrupt the registry rather than tidy it.
Releases built before the fork went amd64-only are multi-architecture, so such a tagged image is an OCI index that holds no layers itself and only references the per-architecture manifests, and those referenced manifests appear in the package version list as untagged versions.
Deleting untagged versions on sight therefore destroys the architectures out from under every tag it leaves alone, and the tag still resolves while the pull fails.
So the script reads the index of everything it keeps and keeps what that index references too.
It fails closed in both directions: it refuses to run when nothing would be kept, which is what an unexpected API response looks like, and it aborts without deleting anything when an index it needs cannot be read.
It is a dry run unless given `--delete`, which is worth using before trusting a change to the retention rules.

## Reapplying the fork policy

`hack/fork-policy.sh` deletes the files this fork deliberately removes, and exists because two things keep bringing them back.
Merging upstream reintroduces any of them upstream has touched, as a modify/delete conflict git cannot settle on its own, not even with `-X ours`, which only resolves content hunks inside a file.
`make rekres` regenerates every workflow, since kres offers no way to turn that off.
The resolution is identical every time, so the sync workflow runs the script mid-merge and anything still conflicting afterwards is a real decision for a human.
Run it after any local `make rekres` too.

kres has no way to turn workflow generation off.
There is no CLI flag for it, and `enabled: false` on the `common.GHWorkflow` node in `.kres.yaml` is silently ignored, regenerating the workflow anyway and only dropping the runner group setting.
So `make rekres` resurrects every deleted workflow, and they have to be deleted again afterwards.
kres does leave files it never generates alone, so the hand-written workflow survives untouched, which is why it must not be declared in `.kres.yaml`.

kres auto-detects tracked root-level `.md` files and wires them into the `Dockerfile` markdown-lint stage and `.dockerignore`.
Personal untracked files, for example a git-ignored `CLAUDE.local.md`, are left out.
That is why every committed root `.md` file, including this one, must pass markdownlint (see the markdown note at the top).

The boot-assets stage image is pinned in `.kres.yaml` as `ghcr.io/siderolabs/talos-metal-agent-boot-assets:<imager>-agent-<agent-version>`.
Repin it and rekres when you want newer default local-dev assets, and always use the upstream `siderolabs` image rather than a fork build.

The iPXE image is pinned in the `common.SourceAssets` document of `.kres.yaml`, which materializes the iPXE binaries into `internal/provider/ipxe/data/` for the `go:embed` directives.
Those files are git-ignored; the docker build injects them from the image, and `make fetch-source-assets` fetches them for native builds.
After repinning the iPXE image, run `make rekres` and then `make fetch-source-assets` to refresh a local tree.

## Dependency bumps

Bump direct deps only: `go list -m -f '{{if and (not .Main) (not .Indirect)}}{{.Path}}@upgrade{{end}}' all | xargs go get`, then `go mod tidy`.
Never use `-u` or `all`, since those drag indirect deps past what direct deps require.

Bumping `talos/pkg/machinery` (Talos's public API) is almost always safe, including to an alpha, because it is backwards compatible.
When the latest `image-factory` or `omni/client` require a Talos prerelease, pin the prerelease first (`go get github.com/siderolabs/talos@<prerelease> github.com/siderolabs/talos/pkg/machinery@<prerelease>`), then run the direct-deps bump so it resolves cleanly.
A Talos or `omni/client` jump can break a few call sites, so expect to fix them (for example the `omni/client` boot asset API that `internal/provider/installationmedia` calls, or renamed Talos `provision` options), and verify with `go build ./...` first (on a fresh clone, `make fetch-source-assets` before building).

Gates, in order, using the make targets, which are authoritative: `make lint-fmt`, `make lint` (includes govulncheck and markdownlint), `make generate`, and `make unit-tests`.

## Release process

Releases are cut with the repo's own tooling (`hack/release.sh` and `hack/release.toml`) in two phases.
First a release PR sets `hack/release.toml` `previous` to the latest tag, regenerates version files, runs `hack/release.sh changelog vX` to update the changelog, and creates the `release(vX): prepare release` commit via `hack/release.sh commit vX` (the script adds a DCO sign-off, and commits are GPG-signed when git is configured to sign).
Then, after merge, a signed tag is pushed, which triggers CI to build and push the release image and draft a GitHub release.
The deps bump and the release are separate PRs.

## Commit and PR conventions

Siderolabs PRs often contain a single commit, but multiple commits are fine for separate atomic logical changes (conform sets `maximumOfOneCommit: false`).
A single commit is usually still preferable, since the PR title and body then equal the commit title and body minus the DCO trailer.
Either way, keep PR titles and bodies simple like a commit message, without fancy markdown, and not long like a documentation page.
The commit title follows the conform rules: a `type[(scope)]: imperative summary` line, with types such as `feat`, `fix`, `chore`, `refactor`, `test`, `docs`, and `release`.
Commits carry a DCO `Signed-off-by` trailer (`git commit -s`) and are GPG-signed.
Reference issues inline as sentences, for example `Closes siderolabs/omni-infra-provider-bare-metal#<n>.`

## Related projects

- `siderolabs/booter` is a minimal spin-off carved out of this provider.
  It keeps only the DHCP proxy and the PXE boot serving, with no Omni dependency and no BMC management, to easily PXE-boot Talos machines in any subnet.
  It imports the public PXE packages of this repo for that.
- `siderolabs/omni-infra-provider-proxmox` is a good reference for a dynamic provider built on the SDK.
- Sidero Metal (`siderolabs/sidero`) is the predecessor, kept in maintenance mode.

## Reference pointers

- The authoritative end-to-end guide is the Omni bare-metal infra provider tutorial at <https://docs.siderolabs.com/omni/omni-cluster-setup/setting-up-the-bare-metal-infrastructure-provider>.
- The Omni documentation also covers infrastructure providers (static versus dynamic) and manual bare-metal registration by PXE/iPXE or ISO, for contrast with this automated flow.
- The agent, its boot-assets, and the extensions coupling are documented in the `talos-metal-agent` repo's own `AGENTS.md`.
