// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at http://mozilla.org/MPL/2.0/.

package provider

import (
	"time"

	"github.com/siderolabs/omni-infra-provider-bare-metal/internal/provider/agent"
	"github.com/siderolabs/omni-infra-provider-bare-metal/internal/provider/bmc/pxe"
	"github.com/siderolabs/omni-infra-provider-bare-metal/internal/provider/bmc/redfish"
	"github.com/siderolabs/omni-infra-provider-bare-metal/internal/provider/ipxe"
	"github.com/siderolabs/omni-infra-provider-bare-metal/internal/provider/tls"
)

// Options contains the provider options.
type Options struct {
	IPMIPXEBootMode        string
	DHCPProxyIfaceOrIP     string
	OmniAPIEndpoint        string
	AgentModeTalosVersion  string
	APIListenAddress       string
	APIAdvertiseAddress    string
	APIPowerMgmtStateDir   string
	Name                   string
	Description            string
	BootFromDiskMethod     string
	ExtraMachineConfigPath string
	BootAssetsPath         string
	RPiFirmwarePath        string
	IPXESNPOnlyPath        string

	MachineLabels   []string
	IPXESNPOnlyMACs []string

	TLS               tls.Options
	AgentClient       agent.ClientOptions
	Redfish           redfish.Options
	MinRebootInterval time.Duration
	APIPort           int

	UseLocalBootAssets        bool
	AgentTestMode             bool
	InsecureSkipTLSVerify     bool
	EnableResourceCache       bool
	ClearState                bool
	DisableDHCPProxy          bool
	DisableDHCPProxyBroadcast bool
	SecureBootEnabled         bool
	AllowMachinesWithoutBMC   bool
	AlwaysNetboot             bool
}

// DefaultOptions returns the default provider options.
func DefaultOptions() Options {
	return Options{
		Name:               "Bare Metal",
		Description:        "Bare metal infrastructure provider",
		BootFromDiskMethod: string(ipxe.BootIPXEExit),
		BootAssetsPath:     "/assets",
		IPXESNPOnlyPath:    "/snponly.efi",
		IPMIPXEBootMode:    string(pxe.BootModeUEFI),
		APIPort:            50042,
		MinRebootInterval:  15 * time.Minute,
		Redfish:            redfish.DefaultOptions(),
		TLS: tls.Options{
			Enabled:         false,
			APIPort:         50043,
			AgentSkipVerify: false,
			CATTL:           30 * 365 * 24 * time.Hour, // 30 years
			CertTTL:         24 * time.Hour,
		},
		AgentClient: agent.DefaultClientOptions(),
		// This fork exists for machines that have no BMC, so accepting them is the norm here
		// rather than something to opt into. Pass --allow-machines-without-bmc=false to have a
		// machine that reports no BMC rejected instead.
		AllowMachinesWithoutBMC: true,
	}
}
