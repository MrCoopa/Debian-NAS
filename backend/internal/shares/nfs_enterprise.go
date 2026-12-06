package shares

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var nfsDigitsRegex = regexp.MustCompile(`^[0-9]+$`)

// NfsGlobalConfig models global Linux NFSv3/NFSv4 server settings (/etc/nfs.conf) analogous to TrueNAS SCALE Services -> NFS.
type NfsGlobalConfig struct {
	EnableV3   bool   `json:"enable_v3"`
	EnableV4   bool   `json:"enable_v4"`
	EnableV41  bool   `json:"enable_v41"`
	EnableV42  bool   `json:"enable_v42"`
	Threads    int    `json:"threads"`     // nfsd kernel threads (1..128, default 8)
	UdpEnabled bool   `json:"udp_enabled"` // Allow UDP for legacy NFSv3 clients
	ManageGids bool   `json:"manage_gids"` // Support >16 Unix groups (rpc.mountd --manage-gids)
	BindIP     string `json:"bind_ip"`     // Optional specific IP to listen on (empty = all)
}

func DefaultNfsGlobalConfig() NfsGlobalConfig {
	return NfsGlobalConfig{
		EnableV3:   true,
		EnableV4:   true,
		EnableV41:  true,
		EnableV42:  true,
		Threads:    8,
		UdpEnabled: false,
		ManageGids: true,
		BindIP:     "",
	}
}

func NormalizeNfsGlobalConfig(in NfsGlobalConfig) (NfsGlobalConfig, error) {
	out := in
	if !out.EnableV3 && !out.EnableV4 {
		return DefaultNfsGlobalConfig(), fmt.Errorf("at least one NFS protocol (NFSv3 or NFSv4) must be enabled")
	}
	if !out.EnableV4 {
		out.EnableV41 = false
		out.EnableV42 = false
	}
	if out.Threads == 0 {
		out.Threads = 8
	}
	if out.Threads < 1 || out.Threads > 128 {
		return DefaultNfsGlobalConfig(), fmt.Errorf("NFS server threads must be between 1 and 128 (got %d)", out.Threads)
	}
	ip := strings.TrimSpace(out.BindIP)
	if ip != "" {
		if net.ParseIP(ip) == nil {
			return DefaultNfsGlobalConfig(), fmt.Errorf("invalid NFS bind IP address '%s'", ip)
		}
	}
	out.BindIP = ip
	return out, nil
}

func (m *Manager) loadNfsGlobalConfigLocked() {
	m.nfsGlobal = DefaultNfsGlobalConfig()
	if m.nfsGlobalPath == "" {
		return
	}
	if data, err := os.ReadFile(m.nfsGlobalPath); err == nil {
		var parsed NfsGlobalConfig
		if json.Unmarshal(data, &parsed) == nil {
			if norm, nErr := NormalizeNfsGlobalConfig(parsed); nErr == nil {
				m.nfsGlobal = norm
			}
		}
	}
}

func (m *Manager) saveNfsGlobalConfigFileLocked() error {
	if m.mockMode || m.nfsGlobalPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.nfsGlobalPath), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m.nfsGlobal, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.nfsGlobalPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.nfsGlobalPath)
}

func (m *Manager) GetNfsGlobalConfig() NfsGlobalConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.nfsGlobal
}

func (m *Manager) SaveNfsGlobalConfig(cfg NfsGlobalConfig) (NfsGlobalConfig, error) {
	norm, err := NormalizeNfsGlobalConfig(cfg)
	if err != nil {
		return m.GetNfsGlobalConfig(), err
	}

	m.mu.Lock()
	prev := m.nfsGlobal
	m.nfsGlobal = norm
	if err := m.saveNfsGlobalConfigFileLocked(); err != nil {
		m.nfsGlobal = prev
		m.mu.Unlock()
		return prev, fmt.Errorf("failed saving nfs_global.json: %w", err)
	}
	if m.mockMode {
		m.mu.Unlock()
		return norm, nil
	}
	if err := m.syncNfsKernelConfLocked(); err != nil {
		m.nfsGlobal = prev
		_ = m.saveNfsGlobalConfigFileLocked()
		_ = m.syncNfsKernelConfLocked()
		m.mu.Unlock()
		return prev, err
	}
	m.mu.Unlock()

	_, _ = m.execCmd(10*time.Second, "systemctl", "restart", "nfs-server")
	return norm, nil
}

func boolYN(v bool) string {
	if v {
		return "y"
	}
	return "n"
}

// renderNfsConf updates [nfsd] and [mountd] sections in /etc/nfs.conf cleanly while preserving unrelated sections.
func renderNfsConf(existing string, cfg NfsGlobalConfig) string {
	norm, err := NormalizeNfsGlobalConfig(cfg)
	if err != nil {
		norm = DefaultNfsGlobalConfig()
	}

	var kept []string
	curSection := ""
	sc := bufio.NewScanner(strings.NewReader(existing))
	for sc.Scan() {
		raw := sc.Text()
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			curSection = strings.ToLower(trimmed)
			if curSection == "[nfsd]" || curSection == "[mountd]" {
				continue
			}
			kept = append(kept, raw)
			continue
		}
		if curSection == "[nfsd]" || curSection == "[mountd]" {
			continue
		}
		kept = append(kept, raw)
	}
	for len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) == "" {
		kept = kept[:len(kept)-1]
	}

	var sb strings.Builder
	if len(kept) > 0 {
		sb.WriteString(strings.Join(kept, "\n"))
		sb.WriteString("\n\n")
	} else {
		sb.WriteString("# /etc/nfs.conf - Managed by Debian NAS\n\n")
	}

	sb.WriteString("[nfsd]\n")
	sb.WriteString(fmt.Sprintf("threads = %d\n", norm.Threads))
	sb.WriteString(fmt.Sprintf("udp = %s\n", boolYN(norm.UdpEnabled)))
	sb.WriteString("tcp = y\n")
	sb.WriteString(fmt.Sprintf("vers3 = %s\n", boolYN(norm.EnableV3)))
	sb.WriteString(fmt.Sprintf("vers4 = %s\n", boolYN(norm.EnableV4)))
	sb.WriteString(fmt.Sprintf("vers4.0 = %s\n", boolYN(norm.EnableV4)))
	sb.WriteString(fmt.Sprintf("vers4.1 = %s\n", boolYN(norm.EnableV4 && norm.EnableV41)))
	sb.WriteString(fmt.Sprintf("vers4.2 = %s\n", boolYN(norm.EnableV4 && norm.EnableV42)))
	if norm.BindIP != "" {
		sb.WriteString(fmt.Sprintf("host = %s\n", norm.BindIP))
	}

	sb.WriteString("\n[mountd]\n")
	sb.WriteString(fmt.Sprintf("manage-gids = %s\n", boolYN(norm.ManageGids)))

	return sb.String()
}

func (m *Manager) syncNfsKernelConfLocked() error {
	if m.mockMode {
		return nil
	}
	const nfsConfPath = "/etc/nfs.conf"
	existing := ""
	if b, err := os.ReadFile(nfsConfPath); err == nil {
		existing = string(b)
	}
	rendered := renderNfsConf(existing, m.nfsGlobal)
	if rendered == existing {
		return nil
	}
	tmp := nfsConfPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(rendered), 0644); err != nil {
		return fmt.Errorf("failed writing /etc/nfs.conf: %w", err)
	}
	if err := os.Rename(tmp, nfsConfPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("failed committing /etc/nfs.conf: %w", err)
	}
	return nil
}

// populateNfsFieldsFromOptions parses kernel export options into structured NfsExport fields.
func populateNfsFieldsFromOptions(e *NfsExport) {
	if e == nil {
		return
	}
	if e.Preset == "" {
		e.Preset = "default"
	}
	e.SyncMode = "sync"
	e.SquashMode = "no_root_squash"
	e.Security = "sys"
	e.SubtreeCheck = false
	e.Crossmnt = false
	e.InsecurePorts = false

	for _, rawOpt := range strings.Split(e.Options, ",") {
		opt := strings.TrimSpace(rawOpt)
		if opt == "" {
			continue
		}
		switch {
		case opt == "ro":
			e.ReadOnly = true
		case opt == "rw":
			e.ReadOnly = false
		case opt == "async":
			e.SyncMode = "async"
		case opt == "sync":
			e.SyncMode = "sync"
		case opt == "subtree_check":
			e.SubtreeCheck = true
		case opt == "no_subtree_check":
			e.SubtreeCheck = false
		case opt == "root_squash":
			e.SquashMode = "root_squash"
		case opt == "no_root_squash":
			e.SquashMode = "no_root_squash"
		case opt == "all_squash":
			e.SquashMode = "all_squash"
		case opt == "crossmnt":
			e.Crossmnt = true
		case opt == "insecure":
			e.InsecurePorts = true
		case strings.HasPrefix(opt, "anonuid="):
			e.AnonUid = strings.TrimPrefix(opt, "anonuid=")
		case strings.HasPrefix(opt, "anongid="):
			e.AnonGid = strings.TrimPrefix(opt, "anongid=")
		case strings.HasPrefix(opt, "sec="):
			e.Security = strings.TrimPrefix(opt, "sec=")
		}
	}
}

// normalizeNfsExportEnterprise normalizes presets, structured fields, and builds canonical kernel options.
func normalizeNfsExportEnterprise(e *NfsExport, hasStructuredFields bool) error {
	if e == nil {
		return fmt.Errorf("nil NFS export")
	}

	preset := strings.ToLower(strings.TrimSpace(e.Preset))
	switch preset {
	case "", "default":
		preset = "default"
	case "proxmox", "kubernetes", "media", "readonly":
	default:
		return fmt.Errorf("invalid NFS preset '%s'", e.Preset)
	}
	e.Preset = preset

	if !hasStructuredFields && strings.TrimSpace(e.Options) != "" {
		// Preserve existing callers that only pass Options + ReadOnly
		ro := e.ReadOnly
		populateNfsFieldsFromOptions(e)
		e.ReadOnly = ro
		e.Enabled = !e.Disabled
		return nil
	}

	if preset == "readonly" {
		e.ReadOnly = true
	}

	syncMode := strings.ToLower(strings.TrimSpace(e.SyncMode))
	switch syncMode {
	case "", "sync":
		syncMode = "sync"
	case "async":
	default:
		return fmt.Errorf("invalid NFS sync_mode '%s' (allowed: sync, async)", e.SyncMode)
	}
	e.SyncMode = syncMode

	squash := strings.ToLower(strings.TrimSpace(e.SquashMode))
	switch squash {
	case "", "no_root_squash":
		squash = "no_root_squash"
	case "root_squash", "all_squash":
	default:
		return fmt.Errorf("invalid NFS squash_mode '%s'", e.SquashMode)
	}
	e.SquashMode = squash

	sec := strings.ToLower(strings.TrimSpace(e.Security))
	switch sec {
	case "", "sys":
		sec = "sys"
	case "krb5", "krb5i", "krb5p":
	default:
		return fmt.Errorf("invalid NFS security '%s' (allowed: sys, krb5, krb5i, krb5p)", e.Security)
	}
	e.Security = sec

	uid := strings.TrimSpace(e.AnonUid)
	if uid != "" {
		n, err := strconv.Atoi(uid)
		if err != nil || n < 0 || !nfsDigitsRegex.MatchString(uid) {
			return fmt.Errorf("invalid anon_uid '%s': must be numeric", e.AnonUid)
		}
	}
	e.AnonUid = uid

	gid := strings.TrimSpace(e.AnonGid)
	if gid != "" {
		n, err := strconv.Atoi(gid)
		if err != nil || n < 0 || !nfsDigitsRegex.MatchString(gid) {
			return fmt.Errorf("invalid anon_gid '%s': must be numeric", e.AnonGid)
		}
	}
	e.AnonGid = gid

	var opts []string
	if e.ReadOnly {
		opts = append(opts, "ro")
	} else {
		opts = append(opts, "rw")
	}
	opts = append(opts, e.SyncMode)
	if e.SubtreeCheck {
		opts = append(opts, "subtree_check")
	} else {
		opts = append(opts, "no_subtree_check")
	}
	opts = append(opts, e.SquashMode)
	if e.Crossmnt {
		opts = append(opts, "crossmnt")
	}
	if e.InsecurePorts {
		opts = append(opts, "insecure")
	}
	if e.Security != "" && e.Security != "sys" {
		opts = append(opts, "sec="+e.Security)
	}
	if e.AnonUid != "" {
		opts = append(opts, "anonuid="+e.AnonUid)
	}
	if e.AnonGid != "" {
		opts = append(opts, "anongid="+e.AnonGid)
	}

	e.Options = strings.Join(opts, ",")
	e.Enabled = !e.Disabled
	return nil
}
