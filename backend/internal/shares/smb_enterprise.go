package shares

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"debian-nas/internal/validate"
)

var (
	smbWorkgroupRegex   = regexp.MustCompile(`^[A-Z0-9._-]{1,15}$`)
	smbNetbiosNameRegex = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{0,14}$`)
	smbHostTokenRegex   = regexp.MustCompile(`^[a-zA-Z0-9.:/_*-]+$`)
)

// SmbGlobalConfig models enterprise-grade global Samba & Windows Discovery settings (analogous to TrueNAS SCALE Services -> SMB).
type SmbGlobalConfig struct {
	Workgroup       string `json:"workgroup"`        // Default: "WORKGROUP"
	NetbiosName     string `json:"netbios_name"`     // Optional 1..15 chars; empty = OS hostname
	ServerString    string `json:"server_string"`    // Default: "%h (Debian NAS)"
	MinProtocol     string `json:"min_protocol"`     // "SMB2" (default), "SMB3", "NT1" (legacy scanners/MFPs)
	Ntlmv1Auth      bool   `json:"ntlmv1_auth"`      // Allow NTLMv1 auth (ntlmv1-permitted) for printers/scanners
	ServerSigning   string `json:"server_signing"`   // "default", "mandatory", "disabled"
	SmbEncryption   string `json:"smb_encryption"`   // "default", "desired", "required", "off"
	LocalMaster     bool   `json:"local_master"`     // NetBIOS Local Master Browser (nmbd)
	EnableWsdd      bool   `json:"enable_wsdd"`      // Windows 10/11 Explorer Network Discovery (wsdd2 / wsdd)
	AppleExtensions bool   `json:"apple_extensions"` // fruit:aapl = yes in [global]
	Multichannel    bool   `json:"multichannel"`     // SMB3 Multichannel (server multi channel support = yes)
	EnableHomes     bool   `json:"enable_homes"`     // Per-user [homes] SMB share
	HomesPath       string `json:"homes_path,omitempty"`
	AuxParams       string `json:"aux_params,omitempty"`
}

var dangerousSmbAuxKeys = map[string]bool{
	"include":               true,
	"config file":           true,
	"preexec":               true,
	"root preexec":          true,
	"postexec":              true,
	"root postexec":         true,
	"magic script":          true,
	"dfree command":         true,
	"passwd program":        true,
	"add user script":       true,
	"delete user script":    true,
	"add group script":      true,
	"delete group script":   true,
	"add machine script":    true,
	"add share command":     true,
	"change share command":  true,
	"delete share command":  true,
	"wins hook":             true,
	"panic action":          true,
	"passdb backend":        true,
}

// SanitizeSmbAuxParams validates multi-line Samba auxiliary "key = value" directives against section/command injection.
func SanitizeSmbAuxParams(raw string) ([]string, string, error) {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	var outLines []string
	for idx, line := range strings.Split(norm, "\n") {
		if strings.ContainsRune(line, '\x00') {
			return nil, "", fmt.Errorf("auxiliary parameter line %d contains null byte", idx+1)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") || strings.ContainsAny(trimmed, "[]") {
			return nil, "", fmt.Errorf("auxiliary parameter line %d cannot contain section brackets ([ ])", idx+1)
		}
		parts := strings.SplitN(trimmed, "=", 2)
		if len(parts) != 2 {
			return nil, "", fmt.Errorf("auxiliary parameter line %d (%q) must be in 'key = value' format", idx+1, trimmed)
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if key == "" || val == "" {
			return nil, "", fmt.Errorf("auxiliary parameter line %d (%q) cannot have empty key or value", idx+1, trimmed)
		}
		lowerKey := strings.ToLower(strings.Join(strings.Fields(key), " "))
		if dangerousSmbAuxKeys[lowerKey] {
			return nil, "", fmt.Errorf("auxiliary parameter %q is restricted for security reasons", key)
		}
		outLines = append(outLines, fmt.Sprintf("%s = %s", key, val))
	}
	return outLines, strings.Join(outLines, "\n"), nil
}

func DefaultSmbGlobalConfig() SmbGlobalConfig {
	return SmbGlobalConfig{
		Workgroup:       "WORKGROUP",
		NetbiosName:     "",
		ServerString:    "%h (Debian NAS)",
		MinProtocol:     "SMB2",
		Ntlmv1Auth:      false,
		ServerSigning:   "default",
		SmbEncryption:   "default",
		LocalMaster:     true,
		EnableWsdd:      true,
		AppleExtensions: true,
	}
}

func sanitizeSmbText(s string, maxLen int) (string, error) {
	for _, r := range s {
		if r < 32 || r == 127 {
			return "", fmt.Errorf("contains invalid control characters")
		}
	}
	trimmed := strings.TrimSpace(s)
	if strings.ContainsAny(trimmed, "[]=#;") {
		return "", fmt.Errorf("contains forbidden characters ([ ] = # ;)")
	}
	runes := []rune(trimmed)
	if maxLen > 0 && len(runes) > maxLen {
		trimmed = strings.TrimSpace(string(runes[:maxLen]))
	}
	return trimmed, nil
}

func NormalizeSmbGlobalConfig(in SmbGlobalConfig) (SmbGlobalConfig, error) {
	def := DefaultSmbGlobalConfig()

	wgRaw, err := sanitizeSmbText(in.Workgroup, 15)
	if err != nil {
		return def, fmt.Errorf("invalid workgroup: %w", err)
	}
	wg := strings.ToUpper(wgRaw)
	if wg == "" {
		wg = def.Workgroup
	}
	if !smbWorkgroupRegex.MatchString(wg) {
		return def, fmt.Errorf("invalid workgroup '%s': must be 1-15 alphanumeric characters (A-Z, 0-9, -, _, .)", wg)
	}

	nbRaw, err := sanitizeSmbText(in.NetbiosName, 15)
	if err != nil {
		return def, fmt.Errorf("invalid NetBIOS name: %w", err)
	}
	nb := strings.ToUpper(nbRaw)
	if nb != "" {
		if strings.HasSuffix(nb, "-") || !smbNetbiosNameRegex.MatchString(nb) {
			return def, fmt.Errorf("invalid NetBIOS name '%s': must be 1-15 characters (A-Z, 0-9, -) and not start/end with '-'", nb)
		}
	}

	srvStr, err := sanitizeSmbText(in.ServerString, 80)
	if err != nil {
		return def, fmt.Errorf("invalid server description: %w", err)
	}
	if srvStr == "" {
		srvStr = def.ServerString
	}

	minProto := strings.ToUpper(strings.TrimSpace(in.MinProtocol))
	switch minProto {
	case "", "SMB2", "SMB2_02":
		minProto = "SMB2"
	case "SMB3", "SMB3_00":
		minProto = "SMB3"
	case "NT1", "SMB1":
		minProto = "NT1"
	default:
		return def, fmt.Errorf("invalid min_protocol '%s' (allowed: SMB2, SMB3, NT1)", in.MinProtocol)
	}

	signing := strings.ToLower(strings.TrimSpace(in.ServerSigning))
	switch signing {
	case "", "default", "auto":
		signing = "default"
	case "mandatory", "disabled":
	default:
		return def, fmt.Errorf("invalid server_signing '%s' (allowed: default, mandatory, disabled)", in.ServerSigning)
	}

	enc := strings.ToLower(strings.TrimSpace(in.SmbEncryption))
	switch enc {
	case "", "default":
		enc = "default"
	case "desired", "required", "off":
	default:
		return def, fmt.Errorf("invalid smb_encryption '%s' (allowed: default, desired, required, off)", in.SmbEncryption)
	}

	ntlmv1 := in.Ntlmv1Auth
	if minProto == "NT1" {
		// Legacy SMB1 hardware scanners/MFPs require NTLMv1 authentication enabled to log in.
		ntlmv1 = true
	}

	homesPath := strings.TrimSpace(in.HomesPath)
	if homesPath != "" {
		if err := validate.SharePath(homesPath); err != nil {
			return def, fmt.Errorf("invalid homes path: %w", err)
		}
		homesPath = filepath.ToSlash(filepath.Clean(homesPath))
	}

	_, cleanAux, err := SanitizeSmbAuxParams(in.AuxParams)
	if err != nil {
		return def, fmt.Errorf("invalid global auxiliary parameters: %w", err)
	}

	return SmbGlobalConfig{
		Workgroup:       wg,
		NetbiosName:     nb,
		ServerString:    srvStr,
		MinProtocol:     minProto,
		Ntlmv1Auth:      ntlmv1,
		ServerSigning:   signing,
		SmbEncryption:   enc,
		LocalMaster:     in.LocalMaster,
		EnableWsdd:      in.EnableWsdd,
		AppleExtensions: in.AppleExtensions,
		Multichannel:    in.Multichannel,
		EnableHomes:     in.EnableHomes,
		HomesPath:       homesPath,
		AuxParams:       cleanAux,
	}, nil
}

func (m *Manager) loadSmbGlobalConfigLocked() {
	m.smbGlobal = DefaultSmbGlobalConfig()
	if m.smbGlobalPath != "" {
		if data, err := os.ReadFile(m.smbGlobalPath); err == nil {
			var parsed SmbGlobalConfig
			if json.Unmarshal(data, &parsed) == nil {
				if norm, nErr := NormalizeSmbGlobalConfig(parsed); nErr == nil {
					m.smbGlobal = norm
					return
				}
			}
		}
	}
	// Adopt existing workgroup / netbios name / server string from /etc/samba/smb.conf on first upgrade
	if !m.mockMode {
		if raw, err := os.ReadFile("/etc/samba/smb.conf"); err == nil {
			adopted := parseGlobalFromSmbConf(string(raw), m.smbGlobal)
			if norm, nErr := NormalizeSmbGlobalConfig(adopted); nErr == nil {
				m.smbGlobal = norm
			}
		}
	}
}

func parseGlobalFromSmbConf(content string, base SmbGlobalConfig) SmbGlobalConfig {
	out := base
	inGlobal := false
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inGlobal = strings.EqualFold(line, "[global]")
			continue
		}
		if !inGlobal {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(parts[0]))
		v := strings.TrimSpace(parts[1])
		switch k {
		case "workgroup":
			if v != "" {
				out.Workgroup = strings.ToUpper(v)
			}
		case "netbios name":
			out.NetbiosName = strings.ToUpper(v)
		case "server string":
			if v != "" {
				out.ServerString = v
			}
		case "server min protocol":
			up := strings.ToUpper(v)
			if up == "NT1" {
				out.MinProtocol = "NT1"
			} else if strings.HasPrefix(up, "SMB3") {
				out.MinProtocol = "SMB3"
			} else {
				out.MinProtocol = "SMB2"
			}
		case "ntlm auth":
			low := strings.ToLower(v)
			out.Ntlmv1Auth = (low == "yes" || low == "true" || low == "ntlmv1-permitted")
		case "server multi channel support":
			low := strings.ToLower(v)
			out.Multichannel = (low == "yes" || low == "true")
		}
	}
	return out
}

func (m *Manager) saveSmbGlobalConfigFileLocked() error {
	if m.mockMode || m.smbGlobalPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.smbGlobalPath), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m.smbGlobal, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.smbGlobalPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.smbGlobalPath)
}

func (m *Manager) GetSmbGlobalConfig() SmbGlobalConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.smbGlobal
}

func (m *Manager) SaveSmbGlobalConfig(cfg SmbGlobalConfig) (SmbGlobalConfig, error) {
	norm, err := NormalizeSmbGlobalConfig(cfg)
	if err != nil {
		return m.GetSmbGlobalConfig(), err
	}

	m.mu.Lock()
	prev := m.smbGlobal
	m.smbGlobal = norm
	if err := m.saveSmbGlobalConfigFileLocked(); err != nil {
		m.smbGlobal = prev
		m.mu.Unlock()
		return prev, fmt.Errorf("failed saving smb_global.json: %w", err)
	}
	if m.mockMode {
		m.mu.Unlock()
		return norm, nil
	}
	if err := m.syncSambaMasterConfig(); err != nil {
		m.smbGlobal = prev
		_ = m.saveSmbGlobalConfigFileLocked()
		_ = m.syncSambaMasterConfig()
		m.mu.Unlock()
		return prev, err
	}
	m.mu.Unlock()

	m.syncWindowsDiscoveryServices(norm, prev.Workgroup != norm.Workgroup || prev.NetbiosName != norm.NetbiosName)
	return norm, nil
}

func (m *Manager) syncWindowsDiscoveryServices(cfg SmbGlobalConfig, identityChanged bool) {
	if m.mockMode {
		return
	}
	if identityChanged {
		// Restart nmbd when workgroup or NetBIOS name changes so NetBIOS broadcasts update immediately
		_, _ = m.execCmd(8*time.Second, "systemctl", "restart", "nmbd")
	}
	if cfg.EnableWsdd {
		// wsdd2 natively reads workgroup and netbios name from /etc/samba/smb.conf via testparm
		if _, err := m.execCmd(8*time.Second, "systemctl", "enable", "--now", "wsdd2"); err == nil {
			_, _ = m.execCmd(8*time.Second, "systemctl", "restart", "wsdd2")
			return
		}
		if _, err := m.execCmd(8*time.Second, "systemctl", "enable", "--now", "wsdd"); err == nil {
			_, _ = m.execCmd(8*time.Second, "systemctl", "restart", "wsdd")
			return
		}
		if _, err := m.execCmd(8*time.Second, "systemctl", "enable", "--now", "wsdd-server"); err == nil {
			_, _ = m.execCmd(8*time.Second, "systemctl", "restart", "wsdd-server")
		}
	} else {
		_, _ = m.execCmd(5*time.Second, "systemctl", "stop", "wsdd2")
		_, _ = m.execCmd(5*time.Second, "systemctl", "disable", "wsdd2")
		_, _ = m.execCmd(5*time.Second, "systemctl", "stop", "wsdd")
		_, _ = m.execCmd(5*time.Second, "systemctl", "disable", "wsdd")
		_, _ = m.execCmd(5*time.Second, "systemctl", "stop", "wsdd-server")
		_, _ = m.execCmd(5*time.Second, "systemctl", "disable", "wsdd-server")
	}
}

func buildManagedGlobalOpts(cfg SmbGlobalConfig) []string {
	norm, err := NormalizeSmbGlobalConfig(cfg)
	if err != nil {
		norm = DefaultSmbGlobalConfig()
	}

	opts := []string{
		fmt.Sprintf("   workgroup = %s", norm.Workgroup),
	}
	if norm.NetbiosName != "" {
		opts = append(opts, fmt.Sprintf("   netbios name = %s", norm.NetbiosName))
	}
	opts = append(opts,
		fmt.Sprintf("   server string = %s", norm.ServerString),
		"   server role = standalone server",
		"   map to guest = Bad User",
		"   usershare allow guests = yes",
	)

	switch norm.MinProtocol {
	case "NT1":
		opts = append(opts, "   server min protocol = NT1")
	case "SMB3":
		opts = append(opts, "   server min protocol = SMB3")
	default:
		opts = append(opts, "   server min protocol = SMB2")
	}

	if norm.Ntlmv1Auth || norm.MinProtocol == "NT1" {
		opts = append(opts, "   ntlm auth = ntlmv1-permitted")
	} else {
		opts = append(opts, "   ntlm auth = ntlmv2-only")
	}

	switch norm.ServerSigning {
	case "mandatory":
		opts = append(opts, "   server signing = mandatory")
	case "disabled":
		opts = append(opts, "   server signing = disabled")
	default:
		opts = append(opts, "   server signing = default")
	}

	switch norm.SmbEncryption {
	case "desired":
		opts = append(opts, "   server smb encrypt = desired")
	case "required":
		opts = append(opts, "   server smb encrypt = required")
	case "off":
		opts = append(opts, "   server smb encrypt = off")
	default:
		opts = append(opts, "   server smb encrypt = default")
	}

	if norm.LocalMaster {
		opts = append(opts, "   local master = yes", "   preferred master = auto")
	} else {
		opts = append(opts, "   local master = no", "   preferred master = no")
	}

	if norm.AppleExtensions {
		opts = append(opts, "   fruit:aapl = yes")
	} else {
		opts = append(opts, "   fruit:aapl = no")
	}
	if norm.Multichannel {
		opts = append(opts, "   server multi channel support = yes")
	} else {
		opts = append(opts, "   server multi channel support = no")
	}

	opts = append(opts,
		"   socket options = TCP_NODELAY IPTOS_LOWDELAY",
		"   deadtime = 15",
		"   keepalive = 30",
		"   max open files = 65535",
		"   aio read size = 1",
		"   aio write size = 1",
		"   change notify = yes",
		"   kernel change notify = yes",
		"   use sendfile = yes",
		"   getwd cache = yes",
		"   load printers = no",
		"   printing = bsd",
		"   printcap name = /dev/null",
		"   disable spoolss = yes",
		"   show add printer wizard = no",
	)
	if auxLines, _, err := SanitizeSmbAuxParams(norm.AuxParams); err == nil && len(auxLines) > 0 {
		opts = append(opts, "   # nas_global_aux_begin")
		for _, al := range auxLines {
			opts = append(opts, "   "+al)
		}
		opts = append(opts, "   # nas_global_aux_end")
	}
	return opts
}

func validateSmbHostsList(raw string) (string, error) {
	cleaned, err := sanitizeSmbText(raw, 256)
	if err != nil {
		return "", err
	}
	if cleaned == "" {
		return "", nil
	}
	var tokens []string
	for _, tok := range strings.FieldsFunc(cleaned, func(r rune) bool {
		return r == ' ' || r == '\t' || r == ','
	}) {
		if tok == "" {
			continue
		}
		if !smbHostTokenRegex.MatchString(tok) {
			return "", fmt.Errorf("invalid host/subnet entry '%s'", tok)
		}
		tokens = append(tokens, tok)
	}
	return strings.Join(tokens, " "), nil
}

func normalizeSmbMask(mask, fallback string, allowed []string) (string, error) {
	m := strings.TrimSpace(mask)
	if m == "" {
		return fallback, nil
	}
	for _, a := range allowed {
		if m == a {
			return m, nil
		}
	}
	return "", fmt.Errorf("invalid permission mask '%s' (allowed: %s)", m, strings.Join(allowed, ", "))
}

func normalizeSmbShareOptions(s *SmbShare) error {
	if s == nil {
		return fmt.Errorf("nil share")
	}

	preset := strings.ToLower(strings.TrimSpace(s.Preset))
	switch preset {
	case "", "default":
		preset = "default"
	case "scanner", "private", "timemachine", "readonly":
	default:
		return fmt.Errorf("invalid share preset '%s'", s.Preset)
	}
	s.Preset = preset

	switch preset {
	case "timemachine":
		s.TimeMachine = true
	case "readonly":
		s.ReadOnly = true
	case "private":
		s.AccessBasedEnum = true
		if s.CreateMask == "" {
			s.CreateMask = "0660"
		}
		if s.DirectoryMask == "" {
			s.DirectoryMask = "2770"
		}
	case "scanner":
		s.TimeMachine = false
		s.ImmediateSync = true
		if s.SmbEncrypt == "" {
			s.SmbEncrypt = "off"
		}
	}

	var err error
	s.CreateMask, err = normalizeSmbMask(s.CreateMask, "0664", []string{"0664", "0660", "0666", "0644", "0600"})
	if err != nil {
		return err
	}
	s.DirectoryMask, err = normalizeSmbMask(s.DirectoryMask, "2775", []string{"2775", "2770", "2777", "0775", "0770", "0755", "0700"})
	if err != nil {
		return err
	}

	enc := strings.ToLower(strings.TrimSpace(s.SmbEncrypt))
	switch enc {
	case "", "default":
		enc = "default"
	case "desired", "required", "off":
	default:
		return fmt.Errorf("invalid share smb_encrypt '%s'", s.SmbEncrypt)
	}
	s.SmbEncrypt = enc

	s.HostsAllow, err = validateSmbHostsList(s.HostsAllow)
	if err != nil {
		return fmt.Errorf("invalid hosts_allow: %w", err)
	}
	s.HostsDeny, err = validateSmbHostsList(s.HostsDeny)
	if err != nil {
		return fmt.Errorf("invalid hosts_deny: %w", err)
	}

	fu := strings.TrimSpace(s.ForceUser)
	if fu != "" && fu != "nobody" {
		if err := validate.Username(fu); err != nil {
			return fmt.Errorf("invalid force_user: %w", err)
		}
	}
	s.ForceUser = fu

	if s.RecycleRetentionDays < 0 {
		s.RecycleRetentionDays = 0
	} else if s.RecycleRetentionDays > 3650 {
		s.RecycleRetentionDays = 3650
	}

	sf := strings.TrimSpace(s.ShadowFormat)
	if sf != "" {
		if _, err := sanitizeSmbText(sf, 80); err != nil {
			return fmt.Errorf("invalid shadow_format: %w", err)
		}
		if strings.ContainsAny(sf, " \t/") {
			return fmt.Errorf("invalid shadow_format '%s': cannot contain spaces or slashes", sf)
		}
	}
	s.ShadowFormat = sf

	if _, cleanAux, err := SanitizeSmbAuxParams(s.AuxParams); err != nil {
		return fmt.Errorf("invalid share auxiliary parameters: %w", err)
	} else {
		s.AuxParams = cleanAux
	}

	// Deduplicate ValidUsers & ReadOnlyUsers; if a user is in both, Read/Write (ValidUsers) wins
	rwSet := make(map[string]bool)
	var cleanRW []string
	for _, rawU := range s.ValidUsers {
		u := strings.TrimSpace(rawU)
		if u == "" || u == "@nasusers" {
			continue
		}
		if err := validate.Username(u); err != nil {
			return fmt.Errorf("invalid user in valid_users: %w", err)
		}
		low := strings.ToLower(u)
		if !rwSet[low] {
			rwSet[low] = true
			cleanRW = append(cleanRW, u)
		}
	}
	s.ValidUsers = cleanRW

	roSet := make(map[string]bool)
	var cleanRO []string
	for _, rawU := range s.ReadOnlyUsers {
		u := strings.TrimSpace(rawU)
		if u == "" || u == "@nasusers" {
			continue
		}
		if err := validate.Username(u); err != nil {
			return fmt.Errorf("invalid user in read_only_users: %w", err)
		}
		low := strings.ToLower(u)
		if !rwSet[low] && !roSet[low] {
			roSet[low] = true
			cleanRO = append(cleanRO, u)
		}
	}
	s.ReadOnlyUsers = cleanRO

	s.Enabled = !s.Disabled
	return nil
}
