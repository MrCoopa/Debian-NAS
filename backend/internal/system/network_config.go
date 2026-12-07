package system

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	defaultNetworkConfigPath    = "/etc/nas/network_config.json"
	defaultInterfacesDropinPath = "/etc/network/interfaces.d/nas-ui.conf"
	defaultMainInterfacesPath   = "/etc/network/interfaces"
)

var (
	netIfaceNameRegex = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,15}$`)
)

// NetworkInterfaceConfig models managed Ethernet, Bond (LACP/failover), and VLAN configurations.
type NetworkInterfaceConfig struct {
	Name        string   `json:"name"`                   // e.g. ens18, bond0, ens18.10
	Type        string   `json:"type"`                   // "ethernet", "bond", "vlan"
	Mode        string   `json:"mode"`                   // "dhcp", "static", "manual"
	AddressCIDR string   `json:"address_cidr,omitempty"` // e.g. "192.168.2.199/24"
	Gateway     string   `json:"gateway,omitempty"`      // e.g. "192.168.2.1"
	DNS         string   `json:"dns,omitempty"`          // space-separated DNS servers
	MTU         int      `json:"mtu,omitempty"`          // 0=default(1500) or 576..9216 (9000 jumbo)
	BondMode    string   `json:"bond_mode,omitempty"`    // "802.3ad", "active-backup", "balance-rr", "balance-alb"
	BondSlaves  []string `json:"bond_slaves,omitempty"`  // e.g. ["enp3s0", "enp4s0"]
	VlanParent  string   `json:"vlan_parent,omitempty"`  // e.g. "ens18" or "bond0"
	VlanID      int      `json:"vlan_id,omitempty"`      // 1..4094
	Comment     string   `json:"comment,omitempty"`
}

func NormalizeNetworkInterfaceConfig(in NetworkInterfaceConfig) (NetworkInterfaceConfig, error) {
	out := in
	out.Name = strings.TrimSpace(out.Name)
	out.Type = strings.ToLower(strings.TrimSpace(out.Type))
	if out.Type == "" {
		if len(out.BondSlaves) > 0 {
			out.Type = "bond"
		} else if out.VlanParent != "" || out.VlanID > 0 {
			out.Type = "vlan"
		} else {
			out.Type = "ethernet"
		}
	}
	if out.Type != "ethernet" && out.Type != "bond" && out.Type != "vlan" {
		return out, fmt.Errorf("invalid interface type '%s' (allowed: ethernet, bond, vlan)", in.Type)
	}

	if out.Type == "vlan" && out.Name == "" && out.VlanParent != "" && out.VlanID > 0 {
		out.Name = fmt.Sprintf("%s.%d", strings.TrimSpace(out.VlanParent), out.VlanID)
	}
	if !netIfaceNameRegex.MatchString(out.Name) || out.Name == "lo" {
		return out, fmt.Errorf("invalid interface name '%s' (1-15 chars, not loopback)", out.Name)
	}

	out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	if out.Mode == "" {
		if out.AddressCIDR != "" {
			out.Mode = "static"
		} else {
			out.Mode = "dhcp"
		}
	}
	if out.Mode != "dhcp" && out.Mode != "static" && out.Mode != "manual" {
		return out, fmt.Errorf("invalid addressing mode '%s' (allowed: dhcp, static, manual)", in.Mode)
	}

	out.AddressCIDR = strings.TrimSpace(out.AddressCIDR)
	out.Gateway = strings.TrimSpace(out.Gateway)
	out.DNS = strings.TrimSpace(out.DNS)
	out.Comment = strings.TrimSpace(out.Comment)

	if out.Mode == "static" {
		if out.AddressCIDR == "" {
			return out, fmt.Errorf("static IPv4 address with prefix (e.g. 192.168.2.199/24) is required for static mode")
		}
		if !strings.Contains(out.AddressCIDR, "/") {
			out.AddressCIDR += "/24"
		}
		ip, ipNet, err := net.ParseCIDR(out.AddressCIDR)
		if err != nil || ip == nil || ipNet == nil {
			return out, fmt.Errorf("invalid IPv4 CIDR '%s' (expected e.g. 192.168.2.199/24)", out.AddressCIDR)
		}
		ones, _ := ipNet.Mask.Size()
		out.AddressCIDR = fmt.Sprintf("%s/%d", ip.String(), ones)
	}

	if out.Gateway != "" {
		gw := net.ParseIP(out.Gateway)
		if gw == nil {
			return out, fmt.Errorf("invalid gateway IP '%s'", out.Gateway)
		}
		out.Gateway = gw.String()
	}

	if out.DNS != "" {
		var cleanDNS []string
		for _, tok := range strings.FieldsFunc(out.DNS, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' }) {
			ip := net.ParseIP(tok)
			if ip == nil {
				return out, fmt.Errorf("invalid DNS server IP '%s'", tok)
			}
			cleanDNS = append(cleanDNS, ip.String())
		}
		out.DNS = strings.Join(cleanDNS, " ")
	}

	if out.MTU != 0 && (out.MTU < 576 || out.MTU > 9216) {
		return out, fmt.Errorf("invalid MTU %d (must be 0 for default or between 576 and 9216)", out.MTU)
	}

	if out.Type == "bond" {
		out.BondMode = strings.ToLower(strings.TrimSpace(out.BondMode))
		if out.BondMode == "" {
			out.BondMode = "802.3ad"
		}
		switch out.BondMode {
		case "802.3ad", "active-backup", "balance-rr", "balance-xor", "balance-tlb", "balance-alb":
		default:
			return out, fmt.Errorf("unsupported bond mode '%s'", out.BondMode)
		}
		var cleanSlaves []string
		seen := make(map[string]bool)
		for _, s := range out.BondSlaves {
			s = strings.TrimSpace(s)
			if s == "" || s == out.Name || seen[s] {
				continue
			}
			if !netIfaceNameRegex.MatchString(s) {
				return out, fmt.Errorf("invalid bond member interface '%s'", s)
			}
			seen[s] = true
			cleanSlaves = append(cleanSlaves, s)
		}
		if len(cleanSlaves) == 0 {
			return out, fmt.Errorf("bond interface '%s' requires at least one slave interface", out.Name)
		}
		out.BondSlaves = cleanSlaves
	} else {
		out.BondMode = ""
		out.BondSlaves = nil
	}

	if out.Type == "vlan" {
		out.VlanParent = strings.TrimSpace(out.VlanParent)
		if !netIfaceNameRegex.MatchString(out.VlanParent) {
			return out, fmt.Errorf("invalid VLAN parent interface '%s'", out.VlanParent)
		}
		if out.VlanID < 1 || out.VlanID > 4094 {
			return out, fmt.Errorf("VLAN ID must be between 1 and 4094 (got %d)", out.VlanID)
		}
	} else {
		out.VlanParent = ""
		out.VlanID = 0
	}

	return out, nil
}

// renderDebianInterfacesConf renders standard Debian /etc/network/interfaces.d/nas-ui.conf entries.
func renderDebianInterfacesConf(configs []NetworkInterfaceConfig) string {
	var sb strings.Builder
	sb.WriteString("# =====================================================================\n")
	sb.WriteString("# Auto-generated by Debian NAS WebUI (nasd) - DO NOT EDIT MANUALLY\n")
	sb.WriteString("# =====================================================================\n\n")

	sorted := append([]NetworkInterfaceConfig(nil), configs...)
	sort.Slice(sorted, func(i, j int) bool {
		// Emit physical / bond interfaces before VLANs
		rank := func(t string) int {
			switch t {
			case "ethernet":
				return 0
			case "bond":
				return 1
			default:
				return 2
			}
		}
		ri, rj := rank(sorted[i].Type), rank(sorted[j].Type)
		if ri != rj {
			return ri < rj
		}
		return sorted[i].Name < sorted[j].Name
	})

	// If a physical interface is used as a bond slave, ensure it is marked manual rather than dhcp
	bondSlaveSet := make(map[string]bool)
	for _, cfg := range sorted {
		if cfg.Type == "bond" {
			for _, sl := range cfg.BondSlaves {
				bondSlaveSet[sl] = true
			}
		}
	}

	for _, cfg := range sorted {
		if cfg.Type == "ethernet" && bondSlaveSet[cfg.Name] {
			continue
		}
		if cfg.Comment != "" {
			sb.WriteString(fmt.Sprintf("# %s\n", strings.ReplaceAll(cfg.Comment, "\n", " ")))
		}
		sb.WriteString(fmt.Sprintf("auto %s\n", cfg.Name))
		sb.WriteString(fmt.Sprintf("iface %s inet %s\n", cfg.Name, cfg.Mode))
		if cfg.Mode == "static" {
			sb.WriteString(fmt.Sprintf("    address %s\n", cfg.AddressCIDR))
			if cfg.Gateway != "" {
				sb.WriteString(fmt.Sprintf("    gateway %s\n", cfg.Gateway))
			}
			if cfg.DNS != "" {
				sb.WriteString(fmt.Sprintf("    dns-nameservers %s\n", cfg.DNS))
			}
		}
		if cfg.MTU > 0 {
			sb.WriteString(fmt.Sprintf("    mtu %d\n", cfg.MTU))
		}
		if cfg.Type == "bond" {
			sb.WriteString(fmt.Sprintf("    bond-slaves %s\n", strings.Join(cfg.BondSlaves, " ")))
			sb.WriteString(fmt.Sprintf("    bond-mode %s\n", cfg.BondMode))
			sb.WriteString("    bond-miimon 100\n")
			if cfg.BondMode == "802.3ad" {
				sb.WriteString("    bond-lacp-rate fast\n")
				sb.WriteString("    bond-xmit-hash-policy layer3+4\n")
			}
		}
		if cfg.Type == "vlan" {
			sb.WriteString(fmt.Sprintf("    vlan-raw-device %s\n", cfg.VlanParent))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func (c *Collector) loadNetworkConfigsLocked() []NetworkInterfaceConfig {
	data, err := os.ReadFile(defaultNetworkConfigPath)
	if err != nil {
		return nil
	}
	var list []NetworkInterfaceConfig
	if json.Unmarshal(data, &list) == nil {
		return list
	}
	return nil
}

func (c *Collector) saveNetworkConfigsLocked(list []NetworkInterfaceConfig) error {
	if c.mockMode || runtime.GOOS != "linux" {
		c.mockNetConfigs = append([]NetworkInterfaceConfig(nil), list...)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(defaultNetworkConfigPath), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := defaultNetworkConfigPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, defaultNetworkConfigPath)
}

func (c *Collector) ListNetworkConfigs() []NetworkInterfaceConfig {
	c.netCfgMu.RLock()
	defer c.netCfgMu.RUnlock()
	if c.mockMode || runtime.GOOS != "linux" {
		if len(c.mockNetConfigs) > 0 {
			return append([]NetworkInterfaceConfig(nil), c.mockNetConfigs...)
		}
		return []NetworkInterfaceConfig{
			{
				Name:        "ens18",
				Type:        "ethernet",
				Mode:        "static",
				AddressCIDR: "192.168.2.199/24",
				Gateway:     "192.168.2.1",
				DNS:         "192.168.2.1 1.1.1.1",
				MTU:         1500,
				Comment:     "Primary LAN Management",
			},
		}
	}
	return c.loadNetworkConfigsLocked()
}

func (c *Collector) SaveNetworkConfig(cfg NetworkInterfaceConfig, applyNow bool) ([]NetworkInterfaceConfig, error) {
	norm, err := NormalizeNetworkInterfaceConfig(cfg)
	if err != nil {
		return nil, err
	}

	c.netCfgMu.Lock()
	var list []NetworkInterfaceConfig
	if c.mockMode || runtime.GOOS != "linux" {
		list = append([]NetworkInterfaceConfig(nil), c.mockNetConfigs...)
		if len(list) == 0 {
			list = []NetworkInterfaceConfig{
				{Name: "ens18", Type: "ethernet", Mode: "static", AddressCIDR: "192.168.2.199/24", Gateway: "192.168.2.1", DNS: "192.168.2.1", MTU: 1500},
			}
		}
	} else {
		list = c.loadNetworkConfigsLocked()
	}

	replaced := false
	for i := range list {
		if list[i].Name == norm.Name {
			list[i] = norm
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, norm)
	}

	if err := c.saveNetworkConfigsLocked(list); err != nil {
		c.netCfgMu.Unlock()
		return nil, err
	}
	c.netCfgMu.Unlock()

	if applyNow && !c.mockMode && runtime.GOOS == "linux" {
		if err := applyDebianNetworkConfig(list, norm); err != nil {
			return list, err
		}
	}
	return list, nil
}

func (c *Collector) DeleteNetworkConfig(name string, applyNow bool) ([]NetworkInterfaceConfig, error) {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return nil, fmt.Errorf("interface name is required")
	}
	c.netCfgMu.Lock()
	var list []NetworkInterfaceConfig
	if c.mockMode || runtime.GOOS != "linux" {
		list = append([]NetworkInterfaceConfig(nil), c.mockNetConfigs...)
	} else {
		list = c.loadNetworkConfigsLocked()
	}
	filtered := make([]NetworkInterfaceConfig, 0, len(list))
	for _, item := range list {
		if item.Name != clean {
			filtered = append(filtered, item)
		}
	}
	if err := c.saveNetworkConfigsLocked(filtered); err != nil {
		c.netCfgMu.Unlock()
		return nil, err
	}
	c.netCfgMu.Unlock()

	if applyNow && !c.mockMode && runtime.GOOS == "linux" {
		_ = writeDebianInterfacesDropin(filtered)
		_, _ = exec.Command("ifdown", clean).CombinedOutput()
	}
	return filtered, nil
}

func writeDebianInterfacesDropin(list []NetworkInterfaceConfig) error {
	if err := os.MkdirAll(filepath.Dir(defaultInterfacesDropinPath), 0755); err != nil {
		return err
	}
	content := renderDebianInterfacesConf(list)
	tmp := defaultInterfacesDropinPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, defaultInterfacesDropinPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	// Ensure /etc/network/interfaces sources interfaces.d/*
	if mainBytes, err := os.ReadFile(defaultMainInterfacesPath); err == nil {
		mainStr := string(mainBytes)
		if !strings.Contains(mainStr, "interfaces.d") {
			updated := strings.TrimRight(mainStr, "\n") + "\n\nsource /etc/network/interfaces.d/*\n"
			_ = os.WriteFile(defaultMainInterfacesPath, []byte(updated), 0644)
		}
	}
	return nil
}

func applyDebianNetworkConfig(list []NetworkInterfaceConfig, changed NetworkInterfaceConfig) error {
	if err := writeDebianInterfacesDropin(list); err != nil {
		return fmt.Errorf("failed writing %s: %w", defaultInterfacesDropinPath, err)
	}

	// Update /etc/resolv.conf if DNS servers were explicitly provided on a static interface
	if changed.Mode == "static" && changed.DNS != "" {
		if _, err := exec.LookPath("resolvconf"); err != nil {
			var rsb strings.Builder
			rsb.WriteString("# Managed by Debian NAS Network UI\n")
			for _, ns := range strings.Fields(changed.DNS) {
				rsb.WriteString(fmt.Sprintf("nameserver %s\n", ns))
			}
			_ = os.WriteFile("/etc/resolv.conf", []byte(rsb.String()), 0644)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := exec.LookPath("ifreload"); err == nil {
		if out, rErr := exec.CommandContext(ctx, "ifreload", "-a").CombinedOutput(); rErr != nil {
			return fmt.Errorf("ifreload -a failed: %v (%s)", rErr, strings.TrimSpace(string(out)))
		}
		return nil
	}

	if changed.MTU > 0 {
		_, _ = exec.CommandContext(ctx, "ip", "link", "set", "dev", changed.Name, "mtu", fmt.Sprintf("%d", changed.MTU)).CombinedOutput()
	}
	if out, err := exec.CommandContext(ctx, "ifup", "--force", changed.Name).CombinedOutput(); err != nil {
		return fmt.Errorf("ifup %s failed: %v (%s)", changed.Name, err, strings.TrimSpace(string(out)))
	}
	return nil
}
