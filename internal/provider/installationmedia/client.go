// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package installationmedia

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/image-factory/pkg/schematic"
	"github.com/siderolabs/omni/client/pkg/client"
	omniconstants "github.com/siderolabs/omni/client/pkg/constants"
	omnifactory "github.com/siderolabs/omni/client/pkg/imagefactory"
	"github.com/siderolabs/omni/client/pkg/infra"
	"github.com/siderolabs/omni/client/pkg/infra/provision"
	"github.com/siderolabs/omni/client/pkg/omni/resources/omni"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/imager/quirks"
	"go.uber.org/zap"
)

// archArm64 is the arm64 value the iPXE handler passes down, matching iPXE's ${buildarch}.
const archArm64 = "arm64"

var agentModeExtensions = []string{
	// include all firmware extensions
	"siderolabs/amd-ucode",
	"siderolabs/amdgpu-firmware",
	"siderolabs/bnx2-bnx2x",
	"siderolabs/chelsio-firmware",
	"siderolabs/i915-ucode",
	"siderolabs/intel-ice-firmware",
	"siderolabs/intel-ucode",
	"siderolabs/qlogic-firmware",
	"siderolabs/realtek-firmware",
	// include the agent extension itself
	"siderolabs/metal-agent",
}

// agentModeExtensionsArm64 is the agent-mode extension set for arm64 machines.
//
// Every firmware extension in the amd64 set above is for hardware that does not appear on an arm64
// board: Intel and AMD CPU microcode, Intel integrated graphics microcode, AMD GPU firmware, and
// the firmware for server network cards. The factory publishes arm64 variants of all of them, but
// those either carry the x86 payloads verbatim or are near empty shells, so on arm64 they are
// transferred on every netboot for nothing. The CPU microcode alone is about 17 MB, which the
// factory prepends to the initramfs as an uncompressed early cpio archive.
//
// Realtek firmware is kept because USB Ethernet adapters on those chipsets are a common way to give
// a board a second network interface, and agent mode is useless to a machine that cannot reach the
// network.
//
// Note that this is deliberately narrower than what an arm64 server might need: an Ampere class
// machine with a Chelsio or QLogic card would not get its network firmware here.
var agentModeExtensionsArm64 = []string{
	"siderolabs/realtek-firmware",
	// include the agent extension itself
	"siderolabs/metal-agent",
}

// agentModeExtensionsForArch returns the agent-mode extension set to request for the given architecture.
func agentModeExtensionsForArch(arch string) []string {
	if arch == archArm64 {
		return agentModeExtensionsArm64
	}

	return agentModeExtensions
}

// Client resolves a boot request into an iPXE URL through Omni.
//
// Omni picks the factory and authenticates the fetch, so no factory address or credentials live here.
type Client struct {
	resolvedAt            time.Time
	omniClient            *client.Client
	logger                *zap.Logger
	agentModeTalosVersion string
	resolvedVersion       string
	machineConfig         string
	configKernelArg       string
	mu                    sync.Mutex
	secureBootEnabled     bool
}

// NewClient creates a new image factory client.
//
// The machine config goes into the schematics of the Talos versions that support an embedded machine config. Older
// versions get configKernelArg instead, which makes them fetch the machine config from the provider.
func NewClient(omniClient *client.Client, agentModeTalosVersion string, secureBootEnabled bool, machineConfig []byte, configKernelArg string,
	logger *zap.Logger,
) (*Client, error) {
	return &Client{
		omniClient:            omniClient,
		agentModeTalosVersion: agentModeTalosVersion,
		machineConfig:         string(machineConfig),
		configKernelArg:       configKernelArg,
		secureBootEnabled:     secureBootEnabled,
		logger:                logger,
	}, nil
}

// SchematicIPXEURL ensures a schematic exists on the image factory and returns the iPXE URL to it.
//
// If agentMode is true, the schematic will be created with the firmware extensions and the metal-agent extension.
func (c *Client) SchematicIPXEURL(ctx context.Context, agentMode bool, talosVersion, arch string, extensions, extraKernelArgs []string) (string, error) {
	logger := c.logger.With(zap.String("talos_version", talosVersion), zap.String("arch", arch),
		zap.Strings("extensions", extensions), zap.Strings("extra_kernel_args", extraKernelArgs))

	logger.Debug("generate schematic iPXE URL")

	var metaValues []schematic.MetaValue

	if !agentMode && talosVersion == "" {
		return "", fmt.Errorf("talosVersion is required when not booting into agent mode")
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if agentMode {
		var err error

		if talosVersion, err = c.resolveAgentModeTalosVersion(ctx); err != nil {
			return "", err
		}

		logger.Debug("resolved the agent mode Talos version", zap.String("agent_mode_talos_version", talosVersion))

		extensions = agentModeExtensionsForArch(arch)
	}

	sch := schematic.Schematic{
		Customization: schematic.Customization{
			ExtraKernelArgs: extraKernelArgs,
			Meta:            metaValues,
			SystemExtensions: schematic.SystemExtensions{
				OfficialExtensions: extensions,
			},
		},
	}

	sch = withMachineConfig(sch, talosVersion, c.machineConfig, c.configKernelArg)

	media, err := infra.EnsureInstallationMedia(ctx, c.omniClient, talosVersion, sch, provision.MediaSpec{
		Kind:          omnifactory.InstallationMediaKindPXE,
		Platform:      constants.PlatformMetal,
		Architecture:  arch,
		SecureBoot:    c.secureBootEnabled,
		StandaloneURL: true,
	})
	if err != nil {
		return "", fmt.Errorf("failed to resolve the iPXE installation media: %w", err)
	}

	logger.Debug("generated schematic iPXE URL",
		zap.String("schematic_id", media.SchematicID),
		zap.String("image_factory_host", media.ImageFactoryHost),
		zap.Strings("extensions", extensions),
		zap.Strings("extra_kernel_args", sch.Customization.ExtraKernelArgs))

	return media.URL, nil
}

// agentModeTalosVersionTTL is how long a resolved agent mode Talos version is reused, matching the interval Omni refreshes its Talos versions in.
const agentModeTalosVersionTTL = 15 * time.Minute

// resolveAgentModeTalosVersion returns lookupAgentModeTalosVersion, reusing the last result for agentModeTalosVersionTTL.
func (c *Client) resolveAgentModeTalosVersion(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.resolvedVersion != "" && time.Since(c.resolvedAt) < agentModeTalosVersionTTL {
		return c.resolvedVersion, nil
	}

	version, err := lookupAgentModeTalosVersion(ctx, c.omniClient.Omni().State(), c.agentModeTalosVersion)
	if err != nil {
		return "", err
	}

	c.resolvedVersion, c.resolvedAt = version, time.Now()

	return version, nil
}

// defaultVersionLabel marks the TalosVersion that Omni uses as its default.
//
// todo: use omni.LabelDefaultVersion once the Omni client exposes it.
const defaultVersionLabel = "omni.sidero.dev/default-version"

// lookupAgentModeTalosVersion returns the Talos version to boot the agent mode with.
//
// It is the override when set, otherwise the version Omni labels as its default.
// An Omni that labels no version falls back to the default of the Omni client library.
func lookupAgentModeTalosVersion(ctx context.Context, st state.State, override string) (string, error) {
	if override != "" {
		return override, nil
	}

	versions, err := safe.StateListAll[*omni.TalosVersion](ctx, st, state.WithLabelQuery(resource.LabelExists(defaultVersionLabel)))
	if err != nil {
		return "", fmt.Errorf("failed to get the default Talos version from Omni: %w", err)
	}

	if versions.Len() > 0 {
		return versions.Get(0).TypedSpec().Value.Version, nil
	}

	return omniconstants.DefaultTalosVersion, nil
}

// withMachineConfig puts the machine config into the schematic from Talos 1.12 on, and makes older versions fetch it from the provider instead.
func withMachineConfig(sch schematic.Schematic, talosVersion, machineConfig, configKernelArg string) schematic.Schematic {
	if quirks.New(talosVersion).SupportsEmbeddedConfig() {
		sch.Customization.EmbeddedMachineConfiguration = machineConfig

		return sch
	}

	sch.Customization.ExtraKernelArgs = slices.Concat([]string{configKernelArg}, sch.Customization.ExtraKernelArgs)

	return sch
}
