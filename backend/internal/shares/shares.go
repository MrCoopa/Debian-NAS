package shares

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"debian-nas/internal/validate"
)

func runCmdWithTimeout(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}

type ShareType string

const (
	TypeSMB ShareType = "SMB"
	TypeNFS ShareType = "NFS"
)

type SmbShare struct {
	Name            string   `json:"name"`
	Path            string   `json:"path"`
	Comment         string   `json:"comment"`
	Preset          string   `json:"preset,omitempty"`            // "default", "scanner", "private", "timemachine", "readonly"
	ReadOnly        bool     `json:"read_only"`
	GuestOk         bool     `json:"guest_ok"`
	Browseable      *bool    `json:"browseable,omitempty"`        // nil or true => browseable = yes
	AccessBasedEnum bool     `json:"access_based_enum,omitempty"` // access based share enum = yes (ABE)
	TimeMachine          bool     `json:"time_machine"`                     // macOS Time Machine support
	RecycleBin           bool     `json:"recycle_bin,omitempty"`            // vfs_recycle (.recycle/%U)
	RecycleRetentionDays int      `json:"recycle_retention_days,omitempty"` // auto-purge .recycle files older than N days (0 = disabled)
	ShadowCopies         bool     `json:"shadow_copies,omitempty"`          // vfs_shadow_copy2 (Windows Previous Versions from ZFS snapshots)
	ShadowFormat         string   `json:"shadow_format,omitempty"`          // snapshot naming format (default: auto-%Y-%m-%d_%H-%M)
	AuditLog             bool     `json:"audit_log,omitempty"`              // vfs_full_audit logging to syslog/journal
	VetoFiles            bool     `json:"veto_files,omitempty"`             // hide ._*, .DS_Store, Thumbs.db
	ImmediateSync        bool     `json:"immediate_sync,omitempty"`         // oplocks=no, strict sync=yes, aio=0 (Docker/Paperless/Scanner inotify)
	AuxParams            string   `json:"aux_params,omitempty"`             // per-share custom Samba directives (key = value)
	SmbEncrypt           string   `json:"smb_encrypt,omitempty"`            // "default", "desired", "required", "off"
	HostsAllow      string   `json:"hosts_allow,omitempty"`       // IP / CIDR allowlist (e.g. scanner IP)
	HostsDeny       string   `json:"hosts_deny,omitempty"`        // IP / CIDR denylist
	ForceUser       string   `json:"force_user,omitempty"`        // optional forced UNIX user
	CreateMask      string   `json:"create_mask,omitempty"`       // e.g. "0664" or "0660"
	DirectoryMask   string   `json:"directory_mask,omitempty"`    // e.g. "2775" or "2770"
	ValidUsers      []string `json:"valid_users"`                 // Read/Write users (or allowed users if ReadOnly)
	ReadOnlyUsers   []string `json:"read_only_users,omitempty"`   // Additional Read-Only users on a RW share
	Disabled        bool     `json:"disabled,omitempty"`          // true => available = no
	Enabled         bool     `json:"enabled"`
}

func (s *SmbShare) IsBrowseable() bool {
	if s == nil || s.Browseable == nil {
		return true
	}
	return *s.Browseable
}

type NfsExport struct {
	Path           string `json:"path"`
	Comment        string `json:"comment,omitempty"`
	Preset         string `json:"preset,omitempty"`         // "default", "proxmox", "kubernetes", "media", "readonly"
	AllowedClients string `json:"allowed_clients"`          // e.g. "192.168.1.0/24" or "*"
	AllowedHosts   string `json:"allowed_hosts"`            // frontend alias fallback
	Options        string `json:"options"`                  // rw,sync,no_subtree_check,no_root_squash
	SyncMode       string `json:"sync_mode,omitempty"`      // "sync", "async"
	SquashMode     string `json:"squash_mode,omitempty"`    // "no_root_squash", "root_squash", "all_squash"
	SubtreeCheck   bool   `json:"subtree_check,omitempty"`  // false => no_subtree_check
	Security       string `json:"security,omitempty"`       // "sys", "krb5", "krb5i", "krb5p"
	AnonUid        string `json:"anon_uid,omitempty"`       // e.g. "65534"
	AnonGid        string `json:"anon_gid,omitempty"`       // e.g. "65534"
	Crossmnt       bool   `json:"crossmnt,omitempty"`       // traverse child ZFS datasets
	InsecurePorts  bool   `json:"insecure_ports,omitempty"` // allow source ports >1024 (macOS/Docker/K8s)
	ReadOnly       bool   `json:"read_only"`
	Disabled       bool   `json:"disabled,omitempty"`
	Enabled        bool   `json:"enabled"`
}

type StorageUser struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

type Manager struct {
	mu             sync.RWMutex
	permMu         sync.Mutex
	mockMode       bool
	sambaConfDir   string
	nfsConfFile    string
	authConfigPath string
	smbGlobalPath  string
	nfsGlobalPath  string
	smbGlobal      SmbGlobalConfig
	nfsGlobal      NfsGlobalConfig
	smbShares      map[string]*SmbShare
	nfsExports     map[string]*NfsExport
	users          map[string]StorageUser
	userPasswords  map[string]string
	runCmd         func(timeout time.Duration, name string, args ...string) ([]byte, error)
}

func NewManager(mockMode bool, sambaConfDir, nfsConfFile string) *Manager {
	m := &Manager{
		mockMode:       mockMode || runtime.GOOS != "linux",
		sambaConfDir:   sambaConfDir,
		nfsConfFile:    nfsConfFile,
		authConfigPath: "/etc/nas/users_auth.json",
		smbGlobalPath:  "/etc/nas/smb_global.json",
		nfsGlobalPath:  "/etc/nas/nfs_global.json",
		smbGlobal:      DefaultSmbGlobalConfig(),
		nfsGlobal:      DefaultNfsGlobalConfig(),
		smbShares:      make(map[string]*SmbShare),
		nfsExports:     make(map[string]*NfsExport),
		users:          make(map[string]StorageUser),
		userPasswords:  make(map[string]string),
		runCmd:         runCmdWithTimeout,
	}

	if m.mockMode {
		m.initMockShares()
	} else {
		m.loadSmbGlobalConfigLocked()
		m.loadNfsGlobalConfigLocked()
		m.loadUserPasswordsLocked()
		m.loadLinuxShares()
		m.loadLinuxUsers()
		m.ensureLinuxUserGroups()
		_ = m.syncSambaMasterConfig()
		go m.startRecycleCleanerLoop()
	}
	return m
}

func (m *Manager) startRecycleCleanerLoop() {
	// Initial cleanup 2 minutes after daemon boot, then every 6 hours.
	select {
	case <-time.After(2 * time.Minute):
		m.PruneRecycleBins(time.Now())
	}
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for now := range ticker.C {
		m.PruneRecycleBins(now)
	}
}

// PruneRecycleBins deletes files older than RecycleRetentionDays inside <SharePath>/.recycle
// and removes empty user subdirectories, returning the number of purged files.
func (m *Manager) PruneRecycleBins(now time.Time) int {
	m.mu.RLock()
	type recycleTarget struct {
		path string
		days int
	}
	var targets []recycleTarget
	for _, s := range m.smbShares {
		if s == nil || s.Disabled || !s.RecycleBin || s.RecycleRetentionDays <= 0 || strings.TrimSpace(s.Path) == "" {
			continue
		}
		targets = append(targets, recycleTarget{
			path: filepath.Join(s.Path, ".recycle"),
			days: s.RecycleRetentionDays,
		})
	}
	m.mu.RUnlock()

	purged := 0
	for _, t := range targets {
		info, err := os.Lstat(t.path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		cutoff := now.Add(-time.Duration(t.days) * 24 * time.Hour)
		var dirs []string
		_ = filepath.Walk(t.path, func(p string, fi os.FileInfo, walkErr error) error {
			if walkErr != nil || fi == nil {
				return nil
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				if fi.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if fi.IsDir() {
				if p != t.path {
					dirs = append(dirs, p)
				}
				return nil
			}
			if fi.ModTime().Before(cutoff) {
				if os.Remove(p) == nil {
					purged++
				}
			}
			return nil
		})
		// Remove emptied subdirectories deepest-first (never removing .recycle root).
		for i := len(dirs) - 1; i >= 0; i-- {
			entries, rErr := os.ReadDir(dirs[i])
			if rErr == nil && len(entries) == 0 {
				_ = os.Remove(dirs[i])
			}
		}
	}
	return purged
}

func hashUserPassword(username, password string) string {
	u := strings.ToLower(strings.TrimSpace(username))
	h := sha256.Sum256([]byte("debian-nas-auth-v1:" + u + ":" + password))
	return hex.EncodeToString(h[:])
}

func (m *Manager) loadUserPasswordsLocked() {
	if m.authConfigPath == "" {
		return
	}
	data, err := os.ReadFile(m.authConfigPath)
	if err != nil {
		return
	}
	var loaded map[string]string
	if err := json.Unmarshal(data, &loaded); err == nil {
		for k, v := range loaded {
			if k != "" && v != "" {
				m.userPasswords[strings.ToLower(strings.TrimSpace(k))] = v
			}
		}
	}
}

func (m *Manager) saveUserPasswordsLocked() {
	if m.mockMode || m.authConfigPath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(m.authConfigPath), 0755)
	if data, err := json.MarshalIndent(m.userPasswords, "", "  "); err == nil {
		tmpPath := m.authConfigPath + ".tmp"
		if err := os.WriteFile(tmpPath, data, 0600); err == nil {
			_ = os.Rename(tmpPath, m.authConfigPath)
		}
	}
}

// VerifyUserPassword checks whether username is a known account and strictly validates the password
// against stored NAS user hashes, Linux /etc/shadow (via system crypt), or Samba's passdb (NT hash).
func (m *Manager) VerifyUserPassword(username, password string) (validUser bool, hasStoredHash bool, passwordMatch bool) {
	username = strings.ToLower(strings.TrimSpace(username))
	if username == "" || strings.TrimSpace(password) == "" {
		return false, false, false
	}

	m.mu.RLock()
	mockMode := m.mockMode
	expectedHash := m.userPasswords[username]
	if username == "root" || username == "admin" {
		validUser = true
	} else if _, ok := m.users[username]; ok {
		validUser = true
	} else {
		for k := range m.users {
			if strings.EqualFold(k, username) {
				validUser = true
				break
			}
		}
	}
	m.mu.RUnlock()

	// 1. Check authoritative NAS password store (/etc/nas/users_auth.json or mock store).
	// Fail closed if an authoritative hash is stored for this user so old shadow/Samba passwords cannot bypass it.
	if expectedHash != "" {
		actualHash := hashUserPassword(username, password)
		if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) == 1 {
			return true, true, true
		}
		return true, true, false
	}

	if mockMode {
		return validUser, true, false
	}

	// 2. Check Linux /etc/shadow for the user (e.g., root or system user)
	hasShadow, shadowOk := verifyLinuxShadowPassword(username, password)
	if hasShadow {
		validUser = true
		if shadowOk {
			return true, true, true
		}
		return true, true, false
	}

	// 3. Check Samba passdb (pdbedit -L -w <username>) for storage users created via smbpasswd
	hasSamba, sambaOk := verifySambaPassdbPassword(username, password)
	if hasSamba {
		validUser = true
		if sambaOk {
			return true, true, true
		}
		return true, true, false
	}

	if !validUser {
		return false, false, false
	}

	// 4. For the built-in virtual 'admin' account (when no dedicated admin password was configured yet),
	// allow authenticating with root's /etc/shadow password ONLY — NEVER accept regular SMB users' passwords.
	if username == "admin" {
		hasRootShadow, rootShadowOk := verifyLinuxShadowPassword("root", password)
		if hasRootShadow && rootShadowOk {
			return true, true, true
		}
	}

	return true, true, false
}

// verifyLinuxShadowPassword checks a plaintext password against /etc/shadow using Debian's
// built-in perl-base crypt() binding to libcrypt.so (supporting yescrypt $y$, sha512 $6$, bcrypt $2b$, etc.).
func verifyLinuxShadowPassword(username, password string) (hasHash bool, match bool) {
	if runtime.GOOS != "linux" {
		return false, false
	}
	if strings.ContainsAny(password, "\n\r\x00") {
		return false, false
	}
	data, err := os.ReadFile("/etc/shadow")
	if err != nil {
		return false, false
	}
	prefix := username + ":"
	var shadowHash string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, prefix) {
			parts := strings.Split(line, ":")
			if len(parts) >= 2 {
				shadowHash = parts[1]
			}
			break
		}
	}
	if !strings.HasPrefix(shadowHash, "$") {
		return false, false
	}

	// Pass both password and shadowHash over stdin (never in CLI argv / ps aux).
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "perl", "-e", `chomp($pw = <STDIN>); chomp($h = <STDIN>); exit(crypt($pw, $h) eq $h ? 0 : 1)`)
	cmd.Stdin = strings.NewReader(password + "\n" + shadowHash + "\n")
	if err := cmd.Run(); err == nil {
		return true, true
	}
	return true, false
}

// verifySambaPassdbPassword verifies a plaintext password against Samba's passdb NT hash (pdbedit -L -w).
func verifySambaPassdbPassword(username, password string) (hasHash bool, match bool) {
	if runtime.GOOS != "linux" {
		return false, false
	}
	out, err := runCmdWithTimeout(3*time.Second, "pdbedit", "-L", "-w", username)
	if err != nil {
		return false, false
	}
	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		parts := strings.Split(line, ":")
		if len(parts) >= 4 && strings.EqualFold(parts[0], username) {
			ntHash := strings.ToUpper(strings.TrimSpace(parts[3]))
			if len(ntHash) == 32 && ntHash != "XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX" && ntHash != "31D6CFE0D16AE931B73C59D7E0C089C0" {
				expected := ntlmHashHex(password)
				return true, subtle.ConstantTimeCompare([]byte(expected), []byte(ntHash)) == 1
			}
		}
	}
	return false, false
}

// ntlmHashHex computes the 32-character uppercase hex NTLM hash (MD4 of UTF-16LE password).
func ntlmHashHex(password string) string {
	u16 := utf16.Encode([]rune(password))
	msg := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(msg[i*2:], v)
	}
	sum := md4Sum(msg)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func md4Sum(data []byte) [16]byte {
	origLen := uint64(len(data))
	buf := make([]byte, len(data), len(data)+72)
	copy(buf, data)
	buf = append(buf, 0x80)
	for len(buf)%64 != 56 {
		buf = append(buf, 0x00)
	}
	var lenBytes [8]byte
	binary.LittleEndian.PutUint64(lenBytes[:], origLen*8)
	buf = append(buf, lenBytes[:]...)

	var a uint32 = 0x67452301
	var b uint32 = 0xefcdab89
	var c uint32 = 0x98badcfe
	var d uint32 = 0x10325476

	var x [16]uint32
	r1Shifts := [4]uint{3, 7, 11, 19}
	r2Idx := [16]int{0, 4, 8, 12, 1, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}
	r2Shifts := [4]uint{3, 5, 9, 13}
	r3Idx := [16]int{0, 8, 4, 12, 2, 10, 6, 14, 1, 9, 5, 13, 3, 11, 7, 15}
	r3Shifts := [4]uint{3, 9, 11, 15}

	for offset := 0; offset < len(buf); offset += 64 {
		block := buf[offset : offset+64]
		for i := 0; i < 16; i++ {
			x[i] = binary.LittleEndian.Uint32(block[i*4:])
		}
		aa, bb, cc, dd := a, b, c, d

		for i := 0; i < 16; i++ {
			f := (b & c) | (^b & d)
			a = bits.RotateLeft32(a+f+x[i], int(r1Shifts[i%4]))
			a, b, c, d = d, a, b, c
		}
		for i := 0; i < 16; i++ {
			g := (b & c) | (b & d) | (c & d)
			a = bits.RotateLeft32(a+g+x[r2Idx[i]]+0x5a827999, int(r2Shifts[i%4]))
			a, b, c, d = d, a, b, c
		}
		for i := 0; i < 16; i++ {
			h := b ^ c ^ d
			a = bits.RotateLeft32(a+h+x[r3Idx[i]]+0x6ed9eba1, int(r3Shifts[i%4]))
			a, b, c, d = d, a, b, c
		}

		a += aa
		b += bb
		c += cc
		d += dd
	}

	var out [16]byte
	binary.LittleEndian.PutUint32(out[0:4], a)
	binary.LittleEndian.PutUint32(out[4:8], b)
	binary.LittleEndian.PutUint32(out[8:12], c)
	binary.LittleEndian.PutUint32(out[12:16], d)
	return out
}

func (m *Manager) initMockShares() {
	m.smbShares = map[string]*SmbShare{
		"Milena": {
			Name:        "Milena",
			Path:        "/mnt/DATA/Fileshare/Milena",
			Comment:     "Milenas Fileshare",
			ReadOnly:    false,
			GuestOk:     false,
			TimeMachine: false,
			ValidUsers:  []string{"milena", "admin"},
			Enabled:     true,
		},
		"Niklas": {
			Name:        "Niklas",
			Path:        "/mnt/DATA/Fileshare/Niklas",
			Comment:     "Niklas Fileshare",
			ReadOnly:    false,
			GuestOk:     false,
			TimeMachine: true,
			ValidUsers:  []string{"niklas", "admin"},
			Enabled:     true,
		},
	}

	m.nfsExports = map[string]*NfsExport{
		"/mnt/DATA/Backup": {
			Path:           "/mnt/DATA/Backup",
			Comment:        "Proxmox & Backup Storage",
			Preset:         "proxmox",
			AllowedClients: "192.168.2.0/24",
			Options:        "rw,sync,no_subtree_check,no_root_squash,crossmnt",
			SyncMode:       "sync",
			SquashMode:     "no_root_squash",
			Security:       "sys",
			Crossmnt:       true,
			Enabled:        true,
		},
		"/mnt/MEDIA-12TB/data": {
			Path:           "/mnt/MEDIA-12TB/data",
			Comment:        "High-Throughput Media Export",
			Preset:         "media",
			AllowedClients: "192.168.2.0/24",
			Options:        "rw,async,no_subtree_check,no_root_squash",
			SyncMode:       "async",
			SquashMode:     "no_root_squash",
			Security:       "sys",
			Enabled:        true,
		},
		"/mnt/SSD-MIRROR/mail-archiver": {
			Path:           "/mnt/SSD-MIRROR/mail-archiver",
			Preset:         "default",
			AllowedClients: "192.168.2.0/24",
			Options:        "rw,sync,no_subtree_check,no_root_squash",
			SyncMode:       "sync",
			SquashMode:     "no_root_squash",
			Security:       "sys",
			Enabled:        true,
		},
	}

	m.users = map[string]StorageUser{
		"root":   {Username: "root", Role: "admin"},
		"admin":  {Username: "admin", Role: "admin"},
		"niklas": {Username: "niklas", Role: "user"},
		"milena": {Username: "milena", Role: "user"},
	}
	m.userPasswords["root"] = hashUserPassword("root", "openmediavault")
	m.userPasswords["admin"] = hashUserPassword("admin", "openmediavault")
}

func (m *Manager) loadLinuxShares() {
	// 1. Read existing SMB shares from conf.d
	if entries, err := os.ReadDir(m.sambaConfDir); err == nil {
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".conf") {
				shareName := strings.TrimSuffix(entry.Name(), ".conf")
				fullPath := filepath.Join(m.sambaConfDir, entry.Name())
				if share := m.parseSmbConfigFile(fullPath, shareName); share != nil {
					m.smbShares[shareName] = share
				}
			}
		}
	}

	// 2. Read existing NFS exports (including disabled entries and # nas_nfs_meta metadata)
	if f, err := os.Open(m.nfsConfFile); err == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		var pendingMeta struct {
			Preset  string `json:"preset"`
			Comment string `json:"comment"`
		}
		hasPendingMeta := false
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				hasPendingMeta = false
				continue
			}
			if strings.HasPrefix(line, "# nas_nfs_meta ") {
				rawMeta := strings.TrimSpace(strings.TrimPrefix(line, "# nas_nfs_meta "))
				pendingMeta.Preset = ""
				pendingMeta.Comment = ""
				if json.Unmarshal([]byte(rawMeta), &pendingMeta) == nil {
					hasPendingMeta = true
				}
				continue
			}
			isDisabled := false
			if strings.HasPrefix(line, "# [DISABLED] ") {
				isDisabled = true
				line = strings.TrimSpace(strings.TrimPrefix(line, "# [DISABLED] "))
			} else if strings.HasPrefix(line, "#") {
				continue
			}
			if exp := parseNfsExportLine(line); exp != nil {
				if hasPendingMeta {
					if pendingMeta.Preset != "" {
						exp.Preset = pendingMeta.Preset
					}
					exp.Comment = pendingMeta.Comment
					hasPendingMeta = false
				}
				if isDisabled {
					exp.Disabled = true
					exp.Enabled = false
				}
				if existing, ok := m.nfsExports[exp.Path]; ok && existing != nil {
					existing.AllowedClients = strings.TrimSpace(existing.AllowedClients + " " + exp.AllowedClients)
				} else {
					m.nfsExports[exp.Path] = exp
				}
			}
		}
	}
}

func parseSmbBool(val string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(val)) {
	case "yes", "true", "1":
		return true, true
	case "no", "false", "0":
		return false, true
	default:
		return false, false
	}
}

func parseNfsExportLine(line string) *NfsExport {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	var expPath, rest string
	if strings.HasPrefix(line, `"`) {
		endQuote := strings.Index(line[1:], `"`)
		if endQuote < 0 {
			return nil
		}
		expPath = line[1 : 1+endQuote]
		rest = strings.TrimSpace(line[2+endQuote:])
	} else {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil
		}
		expPath = fields[0]
		rest = strings.Join(fields[1:], " ")
	}
	parts := strings.Fields(rest)
	if expPath == "" || len(parts) < 1 {
		return nil
	}
	var clients []string
	var rawTokens []string
	firstOpts := ""
	allSameOpts := true

	for i, token := range parts {
		rawTokens = append(rawTokens, token)
		client := token
		opts := "rw,sync,no_subtree_check"
		if idx := strings.Index(token, "("); idx > 0 {
			client = token[:idx]
			opts = strings.TrimSuffix(token[idx+1:], ")")
		}
		if i == 0 {
			firstOpts = opts
		} else if opts != firstOpts {
			allSameOpts = false
		}
		clients = append(clients, client)
	}
	if firstOpts == "" {
		firstOpts = "rw,sync,no_subtree_check"
	}
	allowedClients := strings.Join(clients, " ")
	if !allSameOpts {
		allowedClients = strings.Join(rawTokens, " ")
	}
	if allowedClients == "" {
		allowedClients = "*"
	}
	exp := &NfsExport{
		Path:           expPath,
		Preset:         "default",
		AllowedClients: allowedClients,
		Options:        firstOpts,
		ReadOnly:       strings.Contains(","+firstOpts+",", ",ro,") || strings.HasPrefix(firstOpts, "ro,") || firstOpts == "ro",
		Enabled:        true,
	}
	populateNfsFieldsFromOptions(exp)
	return exp
}

func (m *Manager) parseSmbConfigFile(filePath, name string) *SmbShare {
	b, err := os.ReadFile(filePath)
	if err != nil {
		return nil
	}

	share := &SmbShare{Name: name, Preset: "default", Enabled: true}
	var allValidUsers []string
	var readListUsers []string
	var auxLines []string
	inAux := false

	scanner := bufio.NewScanner(bytes.NewReader(b))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		lowLine := strings.ToLower(line)
		if strings.HasPrefix(lowLine, "# nas_preset =") {
			share.Preset = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(lowLine, "# nas_preset =")))
			continue
		}
		if strings.HasPrefix(lowLine, "# nas_recycle_days =") {
			if days, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(lowLine, "# nas_recycle_days ="))); err == nil && days > 0 {
				share.RecycleRetentionDays = days
			}
			continue
		}
		if lowLine == "# nas_aux_begin" {
			inAux = true
			continue
		}
		if lowLine == "# nas_aux_end" {
			inAux = false
			continue
		}
		if inAux {
			if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, ";") {
				auxLines = append(auxLines, line)
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(parts[0]))
		val := strings.TrimSpace(parts[1])
		switch key {
		case "path":
			share.Path = val
		case "comment":
			share.Comment = val
		case "available":
			if bVal, ok := parseSmbBool(val); ok {
				share.Disabled = !bVal
				share.Enabled = bVal
			}
		case "browseable", "browsable":
			if bVal, ok := parseSmbBool(val); ok {
				bCopy := bVal
				share.Browseable = &bCopy
			}
		case "access based share enum":
			if bVal, ok := parseSmbBool(val); ok {
				share.AccessBasedEnum = bVal
			}
		case "read only":
			if bVal, ok := parseSmbBool(val); ok {
				share.ReadOnly = bVal
			}
		case "writable", "writeable":
			if bVal, ok := parseSmbBool(val); ok {
				share.ReadOnly = !bVal
			}
		case "guest ok", "public":
			if bVal, ok := parseSmbBool(val); ok {
				share.GuestOk = bVal
			}
		case "fruit:time machine":
			if bVal, ok := parseSmbBool(val); ok {
				share.TimeMachine = bVal
			}
		case "vfs objects":
			for _, obj := range strings.Fields(strings.ToLower(val)) {
				switch obj {
				case "recycle":
					share.RecycleBin = true
				case "shadow_copy2":
					share.ShadowCopies = true
				case "full_audit":
					share.AuditLog = true
				}
			}
		case "shadow:format":
			share.ShadowFormat = val
		case "veto files":
			if val != "" {
				share.VetoFiles = true
			}
		case "oplocks":
			if bVal, ok := parseSmbBool(val); ok && !bVal {
				share.ImmediateSync = true
			}
		case "smb encrypt":
			share.SmbEncrypt = strings.ToLower(val)
		case "hosts allow":
			share.HostsAllow = val
		case "hosts deny":
			share.HostsDeny = val
		case "force user":
			if !strings.EqualFold(val, "nobody") {
				share.ForceUser = val
			}
		case "create mask":
			share.CreateMask = val
		case "directory mask":
			share.DirectoryMask = val
		case "valid users":
			for _, u := range strings.Fields(val) {
				if u != "@nasusers" && u != "" {
					allValidUsers = append(allValidUsers, u)
				}
			}
		case "read list":
			for _, u := range strings.Fields(val) {
				if u != "@nasusers" && u != "" {
					readListUsers = append(readListUsers, u)
				}
			}
		}
	}

	if len(readListUsers) > 0 && !share.ReadOnly {
		roMap := make(map[string]bool, len(readListUsers))
		for _, u := range readListUsers {
			roMap[strings.ToLower(u)] = true
		}
		share.ReadOnlyUsers = readListUsers
		var rwOnly []string
		for _, u := range allValidUsers {
			if !roMap[strings.ToLower(u)] {
				rwOnly = append(rwOnly, u)
			}
		}
		share.ValidUsers = rwOnly
	} else {
		share.ValidUsers = allValidUsers
	}
	if len(auxLines) > 0 {
		share.AuxParams = strings.Join(auxLines, "\n")
	}
	return share
}

func (m *Manager) ListSmb() ([]*SmbShare, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var list []*SmbShare
	for _, s := range m.smbShares {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Name < list[j].Name
	})
	return list, nil
}

func (m *Manager) ListNfs() ([]*NfsExport, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var list []*NfsExport
	for _, e := range m.nfsExports {
		list = append(list, e)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Path < list[j].Path
	})
	return list, nil
}

func isManagedSmbGlobalLine(lower string) bool {
	for _, prefix := range []string{
		"workgroup",
		"netbios name",
		"server string",
		"server role",
		"map to guest",
		"usershare allow guests",
		"browseable",
		"server min protocol",
		"client min protocol",
		"server signing",
		"server smb encrypt",
		"local master",
		"preferred master",
		"socket options",
		"deadtime",
		"keepalive",
		"max open files",
		"aio read size",
		"aio write size",
		"change notify",
		"kernel change notify",
		"kernel oplocks",
		"use sendfile",
		"min receivefile size",
		"getwd cache",
		"load printers",
		"printing",
		"printcap name",
		"disable spoolss",
		"show add printer wizard",
		"ntlm auth",
		"fruit:aapl",
		"server multi channel support",
	} {
		if strings.HasPrefix(lower, prefix+" =") || strings.HasPrefix(lower, prefix+"=") {
			return true
		}
	}
	return false
}

func normalizeMainSmbConf(content string) string {
	return normalizeMainSmbConfWithConfig(content, DefaultSmbGlobalConfig())
}

// normalizeMainSmbConfWithConfig keeps all [global] settings inside [global] and places the
// nas-shares.conf include immediately after the [global] section (before any
// subsequent [homes]/[printers] sections) so [global] parameters never bleed into shares.
func normalizeMainSmbConfWithConfig(content string, cfg SmbGlobalConfig) string {
	rawLines := strings.Split(content, "\n")
	var cleanLines []string
	inGlobal := false
	inGlobalAux := false
	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		compact := strings.ReplaceAll(lower, " ", "")
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inGlobal = strings.EqualFold(trimmed, "[global]")
			inGlobalAux = false
		}
		if inGlobal && lower == "# nas_global_aux_begin" {
			inGlobalAux = true
			continue
		}
		if inGlobal && lower == "# nas_global_aux_end" {
			inGlobalAux = false
			continue
		}
		if inGlobalAux {
			continue
		}
		if strings.HasPrefix(compact, "include=/etc/samba/nas-shares.conf") ||
			strings.HasPrefix(compact, "include=/etc/samba/conf.d/") ||
			strings.Contains(trimmed, "Auto-include Debian NAS shares") ||
			strings.Contains(trimmed, "Dynamic Debian NAS shares") {
			continue
		}
		if inGlobal && isManagedSmbGlobalLine(lower) {
			continue
		}
		cleanLines = append(cleanLines, line)
	}

	globalIdx := -1
	for i, line := range cleanLines {
		if strings.EqualFold(strings.TrimSpace(line), "[global]") {
			globalIdx = i
			break
		}
	}
	if globalIdx == -1 {
		cleanLines = append([]string{"[global]"}, cleanLines...)
		globalIdx = 0
	}

	globalOpts := buildManagedGlobalOpts(cfg)

	nextSectionIdx := len(cleanLines)
	for i := globalIdx + 1; i < len(cleanLines); i++ {
		trimmed := strings.TrimSpace(cleanLines[i])
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			nextSectionIdx = i
			break
		}
	}

	var out []string
	out = append(out, cleanLines[:globalIdx+1]...)
	out = append(out, globalOpts...)
	globalBody := cleanLines[globalIdx+1 : nextSectionIdx]
	for len(globalBody) > 0 && strings.TrimSpace(globalBody[len(globalBody)-1]) == "" {
		globalBody = globalBody[:len(globalBody)-1]
	}
	out = append(out, globalBody...)
	out = append(out, "")
	out = append(out, "# Dynamic Debian NAS shares include")
	out = append(out, "include = /etc/samba/nas-shares.conf")
	out = append(out, cleanLines[nextSectionIdx:]...)

	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}

// syncSambaMasterConfig writes all active SMB shares into /etc/samba/nas-shares.conf
// and ensures /etc/samba/smb.conf cleanly includes it after [global].
func (m *Manager) syncSambaMasterConfig() error {
	if m.mockMode {
		return nil
	}

	masterIncludePath := "/etc/samba/nas-shares.conf"
	var sb strings.Builder
	sb.WriteString("# =====================================================================\n")
	sb.WriteString("# Auto-generated by Debian NAS Daemon (nasd) - DO NOT EDIT MANUALLY\n")
	sb.WriteString("# =====================================================================\n\n")

	var names []string
	for name := range m.smbShares {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		s := m.smbShares[name]
		if s == nil {
			continue
		}
		sb.WriteString(m.generateSmbConfig(s))
		sb.WriteString("\n")
	}
	if m.smbGlobal.EnableHomes {
		sb.WriteString(m.generateSmbHomesConfig())
		sb.WriteString("\n")
	}

	tmpMaster := masterIncludePath + ".tmp"
	if err := os.WriteFile(tmpMaster, []byte(sb.String()), 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", masterIncludePath, err)
	}
	if err := os.Rename(tmpMaster, masterIncludePath); err != nil {
		_ = os.Remove(tmpMaster)
		return fmt.Errorf("failed to commit %s: %w", masterIncludePath, err)
	}

	smbConfPath := "/etc/samba/smb.conf"
	if data, err := os.ReadFile(smbConfPath); err == nil {
		updated := normalizeMainSmbConfWithConfig(string(data), m.smbGlobal)
		if updated != string(data) {
			tmpSmb := smbConfPath + ".tmp"
			if err := os.WriteFile(tmpSmb, []byte(updated), 0644); err == nil {
				_ = os.Rename(tmpSmb, smbConfPath)
			}
		}
	}

	// Validate with testparm if available before reloading smbd
	if _, err := exec.LookPath("testparm"); err == nil {
		if out, err := runCmdWithTimeout(5*time.Second, "testparm", "-s"); err != nil {
			return fmt.Errorf("samba config validation (testparm -s) failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	// Reload smbd and nmbd cleanly without dropping existing Windows SMB sessions.
	// Only fall back to systemctl restart if smbd is not running yet.
	_, _ = m.execCmd(5*time.Second, "smbcontrol", "all", "reload-config")
	if _, err := m.execCmd(5*time.Second, "systemctl", "reload", "smbd"); err != nil {
		if out, err2 := m.execCmd(10*time.Second, "systemctl", "restart", "smbd"); err2 != nil {
			return fmt.Errorf("failed to reload Samba (smbd): %v (%s)", err2, strings.TrimSpace(string(out)))
		}
	}
	_, _ = m.execCmd(5*time.Second, "systemctl", "reload", "nmbd")
	return nil
}

func (m *Manager) execCmd(timeout time.Duration, name string, args ...string) ([]byte, error) {
	if m.runCmd != nil {
		return m.runCmd(timeout, name, args...)
	}
	return runCmdWithTimeout(timeout, name, args...)
}

// PathOverlapsMount reports whether a share/export path sits on, beneath, or encompasses a dataset mountpoint.
func PathOverlapsMount(sharePath, mountpoint string) bool {
	sp := strings.TrimRight(filepath.ToSlash(filepath.Clean(strings.TrimSpace(sharePath))), "/")
	mp := strings.TrimRight(filepath.ToSlash(filepath.Clean(strings.TrimSpace(mountpoint))), "/")
	if sp == "" || mp == "" || !strings.HasPrefix(sp, "/") || !strings.HasPrefix(mp, "/") {
		return false
	}
	return sp == mp || strings.HasPrefix(sp, mp+"/") || strings.HasPrefix(mp, sp+"/")
}

// SharesMatchingMountpoints returns SMB share names (sorted) and whether any NFS export overlaps the given mountpoints.
func (m *Manager) SharesMatchingMountpoints(mountpoints []string) ([]string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var smbNames []string
	for name, s := range m.smbShares {
		if s == nil {
			continue
		}
		for _, mp := range mountpoints {
			if PathOverlapsMount(s.Path, mp) {
				smbNames = append(smbNames, name)
				break
			}
		}
	}
	sort.Strings(smbNames)

	hasNfs := false
	for expPath := range m.nfsExports {
		for _, mp := range mountpoints {
			if PathOverlapsMount(expPath, mp) {
				hasNfs = true
				break
			}
		}
		if hasNfs {
			break
		}
	}
	return smbNames, hasNfs
}

// ReleaseShareConnections cleanly closes active client sessions for the listed SMB shares so ZFS can unmount without lazy-detach.
func (m *Manager) ReleaseShareConnections(smbNames []string) {
	if m.mockMode || len(smbNames) == 0 {
		return
	}
	m.closeSambaShares(smbNames)
}

func (m *Manager) closeSambaShares(smbNames []string) {
	seen := make(map[string]bool, len(smbNames))
	for _, rawName := range smbNames {
		name := strings.TrimSpace(rawName)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		// Try smbd first, then all smb daemons in case worker routing needs broadcast.
		_, _ = m.execCmd(5*time.Second, "smbcontrol", "smbd", "close-share", name)
		_, _ = m.execCmd(5*time.Second, "smbcontrol", "all", "close-share", name)
	}
}

func (m *Manager) applySmbDirPermissions(s *SmbShare, recursive bool) error {
	if s == nil {
		return nil
	}
	if err := os.MkdirAll(s.Path, 0775); err != nil {
		return fmt.Errorf("failed to create share directory %s: %w", s.Path, err)
	}

	// Ensure parent mount dirs under /mnt/ have traverse (+x) permission so Samba users can enter the share.
	for p := filepath.Dir(s.Path); strings.HasPrefix(filepath.ToSlash(p), "/mnt/"); p = filepath.Dir(p) {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			if info.Mode().Perm()&0001 == 0 {
				_, _ = m.execCmd(5*time.Second, "chmod", "a+x", p)
			}
		}
	}

	_, _ = m.execCmd(5*time.Second, "chgrp", "nasusers", s.Path)
	if s.ReadOnly {
		_, _ = m.execCmd(5*time.Second, "chmod", "0755", s.Path)
		return nil
	}
	dirMask := s.DirectoryMask
	if dirMask == "" {
		dirMask = "2775"
	}
	_, _ = m.execCmd(5*time.Second, "chmod", dirMask, s.Path)
	if !recursive {
		return nil
	}

	isPrivateMask := strings.HasSuffix(dirMask, "0")
	// Repair existing subfolders/files so imported pools or root-created subdirs become writable for @nasusers.
	// Serialize recursive permission repairs via m.permMu so concurrent share edits never race on the same directory tree.
	done := make(chan struct{})
	go func(targetPath string, stripOther bool) {
		defer close(done)
		m.permMu.Lock()
		defer m.permMu.Unlock()
		pgDirs := m.detectPostgresDirs(targetPath)
		_, _ = m.execCmd(60*time.Second, "chgrp", "-R", "nasusers", targetPath)
		if stripOther {
			_, _ = m.execCmd(60*time.Second, "chmod", "-R", "g+rwX,o-rwx", targetPath)
		} else {
			_, _ = m.execCmd(60*time.Second, "chmod", "-R", "g+rwX", targetPath)
		}
		_, _ = m.execCmd(60*time.Second, "find", targetPath, "-type", "d", "-exec", "chmod", "g+s", "{}", "+")
		m.restorePostgresDirs(pgDirs)
	}(s.Path, isPrivateMask)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		// Large directory tree continues applying permissions in background without blocking HTTP UI
	}
	return nil
}

// RefreshSharesAfterRollback ensures Samba/NFS clients reconnect to the newly rolled-back filesystem mount
// instead of holding stale directory handles or cached SMB2 listings.
func (m *Manager) RefreshSharesAfterRollback(smbNames []string, hasNfs bool) {
	if m.mockMode {
		return
	}
	m.mu.RLock()
	sharesSnapshot := make([]*SmbShare, 0, len(smbNames))
	for _, name := range smbNames {
		if s := m.smbShares[name]; s != nil {
			cp := *s
			sharesSnapshot = append(sharesSnapshot, &cp)
		}
	}
	m.mu.RUnlock()

	for _, s := range sharesSnapshot {
		_ = m.applySmbDirPermissions(s, false)
	}
	if len(smbNames) > 0 {
		m.closeSambaShares(smbNames)
		_, _ = m.execCmd(5*time.Second, "smbcontrol", "all", "reload-config")
		_, _ = m.execCmd(10*time.Second, "systemctl", "reload-or-restart", "smbd")
	}
	if hasNfs {
		_, _ = m.execCmd(10*time.Second, "exportfs", "-ra")
	}
}

func (m *Manager) SaveSmb(s *SmbShare) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := validate.ShareName(s.Name); err != nil {
		return fmt.Errorf("invalid share name: %w", err)
	}
	if err := validate.SharePath(s.Path); err != nil {
		return fmt.Errorf("invalid share path: %w", err)
	}
	if err := validate.ShareComment(s.Comment); err != nil {
		return fmt.Errorf("invalid share comment: %w", err)
	}
	if err := normalizeSmbShareOptions(s); err != nil {
		return err
	}

	prevImmediate := false
	if existing, ok := m.smbShares[s.Name]; ok && existing != nil {
		prevImmediate = existing.ImmediateSync || strings.EqualFold(strings.TrimSpace(existing.Preset), "scanner")
	}

	s.Path = filepath.ToSlash(filepath.Clean(s.Path))
	m.smbShares[s.Name] = s

	if m.mockMode {
		return nil
	}

	if err := os.MkdirAll(m.sambaConfDir, 0755); err != nil {
		return fmt.Errorf("failed to create samba conf.d dir: %w", err)
	}

	// Ensure nasusers group exists and all assigned users belong to nasusers
	_, _ = m.execCmd(5*time.Second, "groupadd", "-f", "nasusers")
	for _, u := range s.ValidUsers {
		_, _ = m.execCmd(5*time.Second, "usermod", "-aG", "nasusers", u)
	}
	for _, u := range s.ReadOnlyUsers {
		_, _ = m.execCmd(5*time.Second, "usermod", "-aG", "nasusers", u)
	}
	if s.ForceUser != "" && s.ForceUser != "nobody" {
		_, _ = m.execCmd(5*time.Second, "usermod", "-aG", "nasusers", s.ForceUser)
	}

	if err := m.applySmbDirPermissions(s, true); err != nil {
		return err
	}

	confPath := filepath.Join(m.sambaConfDir, fmt.Sprintf("%s.conf", s.Name))
	if filepath.Dir(filepath.Clean(confPath)) != filepath.Clean(m.sambaConfDir) {
		return fmt.Errorf("path traversal detected in share name")
	}

	content := m.generateSmbConfig(s)
	tmpPath := confPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(content), 0644); err != nil {
		return fmt.Errorf("failed to write samba share config: %w", err)
	}

	if err := os.Rename(tmpPath, confPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("failed to commit samba share config: %w", err)
	}

	if err := m.syncSambaMasterConfig(); err != nil {
		return err
	}
	// When ImmediateSync / scanner mode is active or toggled, disconnect stale SMB sessions on this
	// share so clients immediately reconnect with oplocks=no / durable handles=no instead of keeping
	// old cached handles from before the config reload.
	curImmediate := s.ImmediateSync || strings.EqualFold(strings.TrimSpace(s.Preset), "scanner")
	if curImmediate || prevImmediate != curImmediate {
		m.closeSambaShares([]string{s.Name})
	}
	return nil
}

func (m *Manager) DeleteSmb(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := validate.ShareName(name); err != nil {
		return fmt.Errorf("invalid share name: %w", err)
	}

	delete(m.smbShares, name)

	if m.mockMode {
		return nil
	}

	confPath := filepath.Join(m.sambaConfDir, fmt.Sprintf("%s.conf", name))
	if filepath.Dir(filepath.Clean(confPath)) == filepath.Clean(m.sambaConfDir) {
		_ = os.Remove(confPath)
	}

	err := m.syncSambaMasterConfig()
	// Forcibly disconnect active SMB clients holding files/directories open on this share.
	_, _ = runCmdWithTimeout(5*time.Second, "smbcontrol", "smbd", "close-share", name)
	return err
}

func (m *Manager) generateSmbHomesConfig() string {
	var sb strings.Builder
	sb.WriteString("# Managed by Debian NAS (User Home Shares)\n[homes]\n")
	sb.WriteString("   comment = Home Directories\n")
	if strings.TrimSpace(m.smbGlobal.HomesPath) != "" {
		base := strings.TrimRight(strings.TrimSpace(m.smbGlobal.HomesPath), "/")
		_ = os.MkdirAll(base, 0775)
		for u := range m.users {
			uDir := filepath.Join(base, u)
			if _, err := os.Stat(uDir); os.IsNotExist(err) {
				if os.MkdirAll(uDir, 0770) == nil {
					_, _ = m.execCmd(3*time.Second, "chown", u+":nasusers", uDir)
				}
			}
		}
		sb.WriteString(fmt.Sprintf("   path = %s/%%S\n", base))
	}
	sb.WriteString("   browseable = no\n")
	sb.WriteString("   read only = no\n")
	sb.WriteString("   writable = yes\n")
	sb.WriteString("   create mask = 0660\n")
	sb.WriteString("   directory mask = 0770\n")
	sb.WriteString("   force group = nasusers\n")
	sb.WriteString("   valid users = %S\n")
	return sb.String()
}

func (m *Manager) generateSmbConfig(s *SmbShare) string {
	readOnly := "no"
	writable := "yes"
	if s.ReadOnly {
		readOnly = "yes"
		writable = "no"
	}
	guestOk := "no"
	if s.GuestOk {
		guestOk = "yes"
	}
	browseable := "yes"
	if !s.IsBrowseable() {
		browseable = "no"
	}
	createMask := strings.TrimSpace(s.CreateMask)
	if createMask == "" {
		if s.Preset == "private" {
			createMask = "0660"
		} else {
			createMask = "0664"
		}
	}
	dirMask := strings.TrimSpace(s.DirectoryMask)
	if dirMask == "" {
		if s.Preset == "private" {
			dirMask = "2770"
		} else {
			dirMask = "2775"
		}
	}
	forceDirMode := dirMask
	if len(forceDirMode) == 4 && forceDirMode[0] == '2' {
		forceDirMode = "0" + forceDirMode[1:]
	}

	preset := strings.ToLower(strings.TrimSpace(s.Preset))
	if preset == "" {
		preset = "default"
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# Managed by Debian NAS\n# nas_preset = %s\n", preset))
	if s.RecycleBin && s.RecycleRetentionDays > 0 {
		sb.WriteString(fmt.Sprintf("# nas_recycle_days = %d\n", s.RecycleRetentionDays))
	}
	sb.WriteString(fmt.Sprintf("[%s]\n", s.Name))
	sb.WriteString(fmt.Sprintf("   path = %s\n", s.Path))
	if s.Comment != "" {
		sb.WriteString(fmt.Sprintf("   comment = %s\n", s.Comment))
	}
	if s.Disabled {
		sb.WriteString("   available = no\n")
	}
	sb.WriteString(fmt.Sprintf("   read only = %s\n", readOnly))
	sb.WriteString(fmt.Sprintf("   writable = %s\n", writable))
	sb.WriteString(fmt.Sprintf("   guest ok = %s\n", guestOk))
	sb.WriteString(fmt.Sprintf("   public = %s\n", guestOk))
	sb.WriteString(fmt.Sprintf("   browseable = %s\n", browseable))
	if s.AccessBasedEnum {
		sb.WriteString("   access based share enum = yes\n")
	}
	sb.WriteString(fmt.Sprintf("   create mask = %s\n", createMask))
	sb.WriteString(fmt.Sprintf("   directory mask = %s\n", dirMask))
	sb.WriteString(fmt.Sprintf("   force create mode = %s\n", createMask))
	sb.WriteString(fmt.Sprintf("   force directory mode = %s\n", forceDirMode))
	sb.WriteString("   ea support = yes\n")
	sb.WriteString("   store dos attributes = yes\n")
	sb.WriteString("   map archive = no\n")
	sb.WriteString("   map hidden = no\n")
	sb.WriteString("   map system = no\n")
	sb.WriteString("   map readonly = no\n")
	sb.WriteString("   strict locking = no\n")
	if preset == "scanner" || s.ImmediateSync {
		// Disable SMB oplocks (also disables SMB2 leases on this share), durable handles, and async/sendfile
		// buffering so smbd flushes synchronously and closes Linux FDs immediately on ZFS — ensuring embedded
		// MFP scanners succeed AND host/Docker inotify watchers (e.g. Paperless consume) receive IN_CLOSE_WRITE without delay.
		sb.WriteString("   strict sync = yes\n")
		sb.WriteString("   sync always = yes\n")
		sb.WriteString("   oplocks = no\n")
		sb.WriteString("   level2 oplocks = no\n")
		sb.WriteString("   durable handles = no\n")
		sb.WriteString("   aio read size = 0\n")
		sb.WriteString("   aio write size = 0\n")
		sb.WriteString("   use sendfile = no\n")
		sb.WriteString("   delete readonly = yes\n")
	} else {
		sb.WriteString("   oplocks = yes\n")
		sb.WriteString("   level2 oplocks = yes\n")
	}

	switch strings.ToLower(strings.TrimSpace(s.SmbEncrypt)) {
	case "desired":
		sb.WriteString("   smb encrypt = desired\n")
	case "required":
		sb.WriteString("   smb encrypt = required\n")
	case "off":
		sb.WriteString("   smb encrypt = off\n")
	}
	if strings.TrimSpace(s.HostsAllow) != "" {
		sb.WriteString(fmt.Sprintf("   hosts allow = %s\n", strings.TrimSpace(s.HostsAllow)))
	}
	if strings.TrimSpace(s.HostsDeny) != "" {
		sb.WriteString(fmt.Sprintf("   hosts deny = %s\n", strings.TrimSpace(s.HostsDeny)))
	}
	if s.VetoFiles {
		sb.WriteString("   veto files = /._*/.DS_Store/Thumbs.db/desktop.ini/\n")
		sb.WriteString("   delete veto files = yes\n")
	}

	if s.GuestOk {
		forceUsr := "nobody"
		if strings.TrimSpace(s.ForceUser) != "" {
			forceUsr = strings.TrimSpace(s.ForceUser)
		}
		sb.WriteString(fmt.Sprintf("   force user = %s\n", forceUsr))
		sb.WriteString("   force group = nasusers\n")
	} else {
		if strings.TrimSpace(s.ForceUser) != "" {
			sb.WriteString(fmt.Sprintf("   force user = %s\n", strings.TrimSpace(s.ForceUser)))
		}
		sb.WriteString("   force group = nasusers\n")
		var allUsers []string
		allUsers = append(allUsers, s.ValidUsers...)
		for _, roU := range s.ReadOnlyUsers {
			allUsers = append(allUsers, roU)
		}
		if len(allUsers) > 0 {
			sb.WriteString(fmt.Sprintf("   valid users = %s\n", strings.Join(allUsers, " ")))
			if !s.ReadOnly {
				if len(s.ValidUsers) > 0 {
					sb.WriteString(fmt.Sprintf("   write list = %s\n", strings.Join(s.ValidUsers, " ")))
				}
				if len(s.ReadOnlyUsers) > 0 {
					sb.WriteString(fmt.Sprintf("   read list = %s\n", strings.Join(s.ReadOnlyUsers, " ")))
				}
			}
		} else {
			sb.WriteString("   valid users = @nasusers\n")
			if !s.ReadOnly {
				sb.WriteString("   write list = @nasusers\n")
			}
		}
	}

	var vfsObjs []string
	if s.TimeMachine {
		vfsObjs = append(vfsObjs, "catia", "fruit", "streams_xattr")
	}
	if s.ShadowCopies {
		vfsObjs = append(vfsObjs, "shadow_copy2")
	}
	if s.RecycleBin {
		vfsObjs = append(vfsObjs, "recycle")
	}
	if s.AuditLog {
		vfsObjs = append(vfsObjs, "full_audit")
	}
	if len(vfsObjs) > 0 {
		sb.WriteString(fmt.Sprintf("   vfs objects = %s\n", strings.Join(vfsObjs, " ")))
	}
	if s.TimeMachine {
		sb.WriteString("   fruit:time machine = yes\n")
		sb.WriteString("   fruit:metadata = stream\n")
		sb.WriteString("   fruit:nfs_aces = no\n")
	}
	if s.ShadowCopies {
		sf := strings.TrimSpace(s.ShadowFormat)
		if sf == "" {
			sf = "auto-%Y-%m-%d_%H-%M"
		}
		sb.WriteString("   shadow:snapdir = .zfs/snapshot\n")
		sb.WriteString("   shadow:snapdirseverywhere = yes\n")
		sb.WriteString("   shadow:sort = desc\n")
		sb.WriteString("   shadow:localtime = yes\n")
		sb.WriteString(fmt.Sprintf("   shadow:format = %s\n", sf))
	}
	if s.RecycleBin {
		sb.WriteString("   recycle:repository = .recycle/%U\n")
		sb.WriteString("   recycle:keeptree = yes\n")
		sb.WriteString("   recycle:versions = yes\n")
		sb.WriteString("   recycle:touch = yes\n")
		sb.WriteString("   recycle:exclude = *.tmp,*.temp,~$*,*.~lock*\n")
	}
	if s.AuditLog {
		sb.WriteString("   full_audit:prefix = %u|%I|%S\n")
		sb.WriteString("   full_audit:success = openat pwrite renameat unlinkat mkdirat\n")
		sb.WriteString("   full_audit:failure = none\n")
		sb.WriteString("   full_audit:facility = LOCAL7\n")
		sb.WriteString("   full_audit:priority = NOTICE\n")
	}
	if auxLines, _, err := SanitizeSmbAuxParams(s.AuxParams); err == nil && len(auxLines) > 0 {
		sb.WriteString("   # nas_aux_begin\n")
		for _, al := range auxLines {
			sb.WriteString("   " + al + "\n")
		}
		sb.WriteString("   # nas_aux_end\n")
	}

	return sb.String()
}

// splitNfsClients splits a client specification string on whitespace and on commas OUTSIDE parentheses,
// preserving per-client option lists such as "192.168.1.10(rw,sync), 192.168.1.20(ro,sync)".
func splitNfsClients(raw string) []string {
	var tokens []string
	var cur strings.Builder
	depth := 0
	for _, r := range raw {
		switch r {
		case '(':
			depth++
			cur.WriteRune(r)
		case ')':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		case ',', ' ', '\t', '\n', '\r':
			if depth == 0 {
				if cur.Len() > 0 {
					tokens = append(tokens, cur.String())
					cur.Reset()
				}
			} else {
				cur.WriteRune(r)
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func normalizeNfsOptionsReadOnly(options string, readOnly bool) string {
	options = strings.TrimSpace(options)
	if options == "" {
		if readOnly {
			return "ro,sync,no_subtree_check,no_root_squash"
		}
		return "rw,sync,no_subtree_check,no_root_squash"
	}
	parts := strings.Split(options, ",")
	var out []string
	foundMode := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == "rw" || p == "ro" {
			if !foundMode {
				if readOnly {
					out = append(out, "ro")
				} else {
					out = append(out, "rw")
				}
				foundMode = true
			}
			continue
		}
		out = append(out, p)
	}
	if !foundMode {
		if readOnly {
			out = append([]string{"ro"}, out...)
		} else {
			out = append([]string{"rw"}, out...)
		}
	}
	return strings.Join(out, ",")
}

func (m *Manager) ensureAncestorsTraversable(targetPath string) {
	for p := filepath.Dir(targetPath); strings.HasPrefix(filepath.ToSlash(p), "/mnt"); p = filepath.Dir(p) {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			_, _ = m.execCmd(5*time.Second, "chmod", "a+x", p)
		}
		if filepath.ToSlash(p) == "/mnt" {
			break
		}
	}
	if info, err := os.Stat("/mnt"); err == nil && info.IsDir() {
		_ = os.Chmod("/mnt", info.Mode().Perm()|0111)
	}
}

func (m *Manager) SaveNfs(e *NfsExport) error {
	if err := validate.SharePath(e.Path); err != nil {
		return fmt.Errorf("invalid export path: %w", err)
	}
	if err := validate.ShareComment(e.Comment); err != nil {
		return fmt.Errorf("invalid comment: %w", err)
	}

	hasStructuredFields := e.SyncMode != "" || e.SquashMode != "" || e.Security != "" ||
		e.AnonUid != "" || e.AnonGid != "" || e.SubtreeCheck || e.Crossmnt || e.InsecurePorts || e.Preset != ""
	if err := normalizeNfsExportEnterprise(e, hasStructuredFields); err != nil {
		return err
	}

	if e.AllowedClients == "" && e.AllowedHosts != "" {
		e.AllowedClients = e.AllowedHosts
	}
	if e.AllowedClients == "" {
		e.AllowedClients = "*"
	}
	clientTokens := splitNfsClients(e.AllowedClients)
	if len(clientTokens) == 0 {
		clientTokens = []string{"*"}
	}
	for _, tok := range clientTokens {
		hostPart := tok
		if idx := strings.Index(tok, "("); idx > 0 && strings.HasSuffix(tok, ")") {
			hostPart = tok[:idx]
			optPart := strings.TrimSuffix(tok[idx+1:], ")")
			if err := validate.NfsOptions(optPart); err != nil {
				return fmt.Errorf("invalid NFS options in client '%s': %w", tok, err)
			}
		}
		if err := validate.NfsClient(hostPart); err != nil {
			return fmt.Errorf("invalid NFS client: %w", err)
		}
	}
	e.AllowedClients = strings.Join(clientTokens, " ")

	if e.Options != "" {
		if err := validate.NfsOptions(e.Options); err != nil {
			return fmt.Errorf("invalid NFS options: %w", err)
		}
	}

	// Normalise options and enforce symmetric ReadOnly consistency (ro <-> rw)
	e.Options = normalizeNfsOptionsReadOnly(e.Options, e.ReadOnly)
	e.Path = filepath.ToSlash(filepath.Clean(e.Path))
	e.Enabled = !e.Disabled

	m.mu.Lock()
	m.nfsExports[e.Path] = e
	isMock := m.mockMode
	if isMock {
		m.mu.Unlock()
		return nil
	}

	// Ensure folder exists with appropriate mode (respecting ReadOnly)
	dirMode := os.FileMode(0777)
	if e.ReadOnly {
		dirMode = 0755
	}
	if _, err := os.Stat(e.Path); os.IsNotExist(err) {
		_ = os.MkdirAll(e.Path, dirMode)
	}
	_ = os.Chmod(e.Path, dirMode)
	m.ensureAncestorsTraversable(e.Path)

	cleanPath := filepath.ToSlash(e.Path)
	m.applyZfsPosixAclForPath(cleanPath)

	if err := m.writeNfsExportsLocked(); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()

	_ = m.FixNfsPermissions(e.Path)
	return nil
}

func (m *Manager) DeleteNfs(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	path = filepath.ToSlash(filepath.Clean(path))
	delete(m.nfsExports, path)

	if m.mockMode {
		return nil
	}

	return m.writeNfsExportsLocked()
}

func (m *Manager) writeNfsExportsLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.nfsConfFile), 0755); err != nil {
		return fmt.Errorf("failed to create nfs conf dir: %w", err)
	}

	var sb strings.Builder
	sb.WriteString("# Managed by Debian NAS\n")
	var paths []string
	for p := range m.nfsExports {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		exp := m.nfsExports[p]
		if exp == nil {
			continue
		}
		options := exp.Options
		if options == "" {
			if exp.ReadOnly {
				options = "ro,sync,no_subtree_check,no_root_squash"
			} else {
				options = "rw,sync,no_subtree_check,no_root_squash"
			}
		}
		clients := exp.AllowedClients
		if clients == "" {
			clients = exp.AllowedHosts
		}
		if clients == "" {
			clients = "*"
		}
		tokens := strings.Fields(clients)
		if len(tokens) == 0 {
			tokens = []string{"*"}
		}
		var formattedSpecs []string
		for _, tok := range tokens {
			if strings.Contains(tok, "(") && strings.HasSuffix(tok, ")") {
				formattedSpecs = append(formattedSpecs, tok)
			} else {
				formattedSpecs = append(formattedSpecs, fmt.Sprintf("%s(%s)", tok, options))
			}
		}
		exportPath := exp.Path
		if strings.ContainsAny(exportPath, " \t") {
			exportPath = fmt.Sprintf("%q", exportPath)
		}
		if exp.Preset != "" || exp.Comment != "" {
			if metaBytes, mErr := json.Marshal(struct {
				Preset  string `json:"preset,omitempty"`
				Comment string `json:"comment,omitempty"`
			}{Preset: exp.Preset, Comment: exp.Comment}); mErr == nil {
				sb.WriteString(fmt.Sprintf("# nas_nfs_meta %s\n", string(metaBytes)))
			}
		}
		if exp.Disabled || !exp.Enabled {
			sb.WriteString(fmt.Sprintf("# [DISABLED] %s %s\n", exportPath, strings.Join(formattedSpecs, " ")))
		} else {
			sb.WriteString(fmt.Sprintf("%s %s\n", exportPath, strings.Join(formattedSpecs, " ")))
		}
	}

	tmpFile := m.nfsConfFile + ".tmp"
	if err := os.WriteFile(tmpFile, []byte(sb.String()), 0644); err != nil {
		return fmt.Errorf("failed to write nfs exports file: %w", err)
	}
	if err := os.Rename(tmpFile, m.nfsConfFile); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("failed to commit nfs exports file: %w", err)
	}

	// Reload NFS kernel exports
	out, err := runCmdWithTimeout(10*time.Second, "exportfs", "-ra")
	if err != nil {
		return fmt.Errorf("exportfs failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *Manager) loadLinuxUsers() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pdbedit", "-L")
	out, err := cmd.Output()
	if err == nil {
		scanner := bufio.NewScanner(bytes.NewReader(out))
		for scanner.Scan() {
			line := scanner.Text()
			parts := strings.Split(line, ":")
			if len(parts) >= 1 && parts[0] != "" {
				role := "user"
				if parts[0] == "root" || parts[0] == "admin" {
					role = "admin"
				}
				m.users[parts[0]] = StorageUser{Username: parts[0], Role: role}
			}
		}
	}
	if len(m.users) == 0 {
		m.users["admin"] = StorageUser{Username: "admin", Role: "admin"}
	}
}

func (m *Manager) ensureLinuxUserGroups() {
	if m.mockMode {
		return
	}
	_, _ = runCmdWithTimeout(5*time.Second, "groupadd", "-f", "nasusers")
	for username := range m.users {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := exec.CommandContext(ctx, "id", username).Run()
		cancel()
		if err == nil {
			_, _ = runCmdWithTimeout(5*time.Second, "usermod", "-aG", "nasusers", username)
		}
	}
	for _, s := range m.smbShares {
		if s != nil && s.Path != "" && !s.ReadOnly {
			if info, err := os.Stat(s.Path); err == nil && info.IsDir() {
				_, _ = runCmdWithTimeout(5*time.Second, "chgrp", "nasusers", s.Path)
				_, _ = runCmdWithTimeout(5*time.Second, "chmod", "2775", s.Path)
			}
		}
	}
}

func (m *Manager) ListUsers() ([]StorageUser, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var list []StorageUser
	for _, u := range m.users {
		list = append(list, u)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Username < list[j].Username
	})
	return list, nil
}

func (m *Manager) CreateUser(username, password, role string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	username = strings.ToLower(strings.TrimSpace(username))
	if err := validate.Username(username); err != nil {
		return fmt.Errorf("invalid username: %w", err)
	}
	if err := validate.Password(password); err != nil {
		return fmt.Errorf("invalid password: %w", err)
	}
	if role == "" {
		role = "user"
	}

	if m.mockMode {
		m.users[username] = StorageUser{Username: username, Role: role}
		m.userPasswords[username] = hashUserPassword(username, password)
		return nil
	}

	// 1. Ensure dedicated 'nasusers' group exists
	_, _ = runCmdWithTimeout(5*time.Second, "groupadd", "-f", "nasusers")

	// 2. Ensure Linux system user exists with nologin shell and nasusers group
	ctxId, cancelId := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelId()
	idCmd := exec.CommandContext(ctxId, "id", username)
	if err := idCmd.Run(); err != nil {
		nologin := "/usr/sbin/nologin"
		if _, err := os.Stat("/usr/sbin/nologin"); err != nil {
			if _, err2 := os.Stat("/sbin/nologin"); err2 == nil {
				nologin = "/sbin/nologin"
			} else {
				nologin = "/bin/false"
			}
		}
		uOut, uErr := runCmdWithTimeout(5*time.Second, "useradd", "-M", "-s", nologin, "-G", "nasusers", "-c", "NAS Storage User", username)
		if uErr != nil {
			outStr := strings.TrimSpace(string(uOut))
			if !strings.Contains(outStr, "already exists") && !strings.Contains(outStr, "existiert bereits") {
				return fmt.Errorf("useradd failed: %v (%s)", uErr, outStr)
			}
		}
	}
	// Always ensure even pre-existing Linux accounts belong to nasusers
	_, _ = runCmdWithTimeout(5*time.Second, "usermod", "-aG", "nasusers", username)

	// 3. Set Samba password via smbpasswd (no shadow / chpasswd needed for nologin storage users)
	if _, err := exec.LookPath("smbpasswd"); err != nil {
		m.users[username] = StorageUser{Username: username, Role: role}
		m.userPasswords[username] = hashUserPassword(username, password)
		m.saveUserPasswordsLocked()
		return nil
	}

	ctxPw, cancelPw := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelPw()
	cmd := exec.CommandContext(ctxPw, "smbpasswd", "-a", "-s", username)
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s\n%s\n", password, password))
	out, err := cmd.CombinedOutput()
	if err != nil {
		outStr := strings.TrimSpace(string(out))
		if strings.Contains(outStr, "Failed to add") || strings.Contains(outStr, "already exists") {
			ctxUp, cancelUp := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelUp()
			updateCmd := exec.CommandContext(ctxUp, "smbpasswd", "-s", username)
			updateCmd.Stdin = strings.NewReader(fmt.Sprintf("%s\n%s\n", password, password))
			if uOut, uErr := updateCmd.CombinedOutput(); uErr != nil {
				return fmt.Errorf("smbpasswd update failed: %v (%s)", uErr, strings.TrimSpace(string(uOut)))
			}
		} else {
			return fmt.Errorf("smbpasswd failed: %v (%s)", err, outStr)
		}
	}

	// 4. Ensure user is enabled in Samba
	_, _ = runCmdWithTimeout(5*time.Second, "smbpasswd", "-e", username)

	m.users[username] = StorageUser{Username: username, Role: role}
	m.userPasswords[username] = hashUserPassword(username, password)
	m.saveUserPasswordsLocked()
	return nil
}

func (m *Manager) DeleteUser(username string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	username = strings.ToLower(strings.TrimSpace(username))
	if err := validate.Username(username); err != nil {
		return fmt.Errorf("invalid username: %w", err)
	}
	if username == "root" {
		return fmt.Errorf("refusing to delete system account 'root'")
	}

	if m.mockMode {
		delete(m.users, username)
		delete(m.userPasswords, username)
		m.removeUserFromAllSharesLocked(username)
		return nil
	}

	// Safety check: verify UID >= 1000 to prevent accidental deletion of system daemons
	uidOut, uidErr := runCmdWithTimeout(5*time.Second, "id", "-u", username)
	if uidErr == nil {
		var uid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(uidOut)), "%d", &uid); err == nil && uid < 1000 {
			return fmt.Errorf("refusing to delete system account with UID %d", uid)
		}
	}

	delete(m.users, username)
	delete(m.userPasswords, username)
	m.saveUserPasswordsLocked()
	m.removeUserFromAllSharesLocked(username)

	_, _ = runCmdWithTimeout(5*time.Second, "smbpasswd", "-x", username)
	out, err := runCmdWithTimeout(10*time.Second, "userdel", username)
	if err != nil {
		outStr := strings.TrimSpace(string(out))
		if !strings.Contains(outStr, "does not exist") && !strings.Contains(outStr, "existiert nicht") {
			return fmt.Errorf("userdel failed: %v (%s)", err, outStr)
		}
	}
	return nil
}

// SetUserPassword updates the password for an existing storage user and syncs with Samba.
func (m *Manager) SetUserPassword(username, password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	username = strings.ToLower(strings.TrimSpace(username))
	if username != "root" {
		if err := validate.Username(username); err != nil {
			return fmt.Errorf("invalid username: %w", err)
		}
	}
	if err := validate.Password(password); err != nil {
		return fmt.Errorf("invalid password: %w", err)
	}

	if m.mockMode {
		if u, ok := m.users[username]; ok {
			m.users[username] = u
		} else {
			m.users[username] = StorageUser{Username: username, Role: "user"}
		}
		m.userPasswords[username] = hashUserPassword(username, password)
		return nil
	}

	// 1. Ensure nasusers group exists and Linux user exists (for virtual admin too)
	_, _ = runCmdWithTimeout(5*time.Second, "groupadd", "-f", "nasusers")
	if _, idErr := runCmdWithTimeout(3*time.Second, "id", username); idErr != nil {
		nologin := "/usr/sbin/nologin"
		if _, statErr := os.Stat(nologin); statErr != nil {
			nologin = "/bin/false"
		}
		_, _ = runCmdWithTimeout(5*time.Second, "useradd", "-M", "-s", nologin, "-G", "nasusers", "-c", "NAS Storage User", username)
	} else {
		_, _ = runCmdWithTimeout(5*time.Second, "usermod", "-aG", "nasusers", username)
	}

	// 2. Set Samba password via smbpasswd
	ctxPw, cancelPw := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelPw()
	cmd := exec.CommandContext(ctxPw, "smbpasswd", "-a", "-s", username)
	cmd.Stdin = strings.NewReader(fmt.Sprintf("%s\n%s\n", password, password))
	out, err := cmd.CombinedOutput()
	if err != nil {
		outStr := strings.TrimSpace(string(out))
		if strings.Contains(outStr, "Failed to add") || strings.Contains(outStr, "already exists") {
			ctxUp, cancelUp := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelUp()
			updateCmd := exec.CommandContext(ctxUp, "smbpasswd", "-s", username)
			updateCmd.Stdin = strings.NewReader(fmt.Sprintf("%s\n%s\n", password, password))
			if uOut, uErr := updateCmd.CombinedOutput(); uErr != nil {
				if username != "admin" {
					return fmt.Errorf("smbpasswd update failed: %v (%s)", uErr, strings.TrimSpace(string(uOut)))
				}
			}
		} else if username != "admin" {
			return fmt.Errorf("smbpasswd failed: %v (%s)", err, outStr)
		}
	}

	// 3. Ensure user is enabled in Samba
	_, _ = runCmdWithTimeout(5*time.Second, "smbpasswd", "-e", username)

	if _, ok := m.users[username]; !ok {
		role := "user"
		if username == "admin" {
			role = "admin"
		}
		m.users[username] = StorageUser{Username: username, Role: role}
	}
	m.userPasswords[username] = hashUserPassword(username, password)
	m.saveUserPasswordsLocked()
	return nil
}

// FixSharePermissions applies appropriate ownership and group permissions on the share path.
func (m *Manager) FixSharePermissions(name string) error {
	m.mu.Lock()
	s, ok := m.smbShares[name]
	if !ok || s == nil {
		m.mu.Unlock()
		return fmt.Errorf("share '%s' not found", name)
	}
	if m.mockMode {
		m.mu.Unlock()
		return nil
	}

	sharePath := s.Path
	isReadOnly := s.ReadOnly
	isGuest := s.GuestOk
	origValidUsers := append([]string(nil), s.ValidUsers...)
	hadRestrictedUsers := !isGuest && len(origValidUsers) > 0

	var activeValidUsers []string
	for _, u := range origValidUsers {
		uClean := strings.ToLower(strings.TrimSpace(u))
		if uClean == "" {
			continue
		}
		_, known := m.users[uClean]
		if !known && uClean != "root" && uClean != "admin" {
			continue
		}
		activeValidUsers = append(activeValidUsers, u)
	}
	if hadRestrictedUsers && len(activeValidUsers) == 0 {
		// Never widen a previously restricted share to @nasusers when its users were deleted!
		activeValidUsers = []string{"root"}
	}

	validUsersChanged := len(activeValidUsers) != len(origValidUsers)
	if !validUsersChanged {
		for i := range activeValidUsers {
			if activeValidUsers[i] != origValidUsers[i] {
				validUsersChanged = true
				break
			}
		}
	}
	if validUsersChanged {
		s.ValidUsers = activeValidUsers
		if m.sambaConfDir != "" {
			confPath := filepath.Join(m.sambaConfDir, fmt.Sprintf("%s.conf", s.Name))
			tmpPath := confPath + ".tmp"
			if err := os.WriteFile(tmpPath, []byte(m.generateSmbConfig(s)), 0644); err == nil {
				_ = os.Rename(tmpPath, confPath)
			}
		}
		_ = m.syncSambaMasterConfig()
	}

	primaryUser := "root"
	if len(activeValidUsers) == 1 && activeValidUsers[0] != "" {
		primaryUser = activeValidUsers[0]
	} else if len(activeValidUsers) > 1 {
		for _, u := range activeValidUsers {
			if u != "" && u != "root" {
				primaryUser = u
				break
			}
		}
	} else {
		for u := range m.users {
			if u != "" && u != "root" && u != "admin" {
				primaryUser = u
				break
			}
		}
		if primaryUser == "root" && len(m.users) > 0 {
			for u := range m.users {
				if u != "" && u != "root" {
					primaryUser = u
					break
				}
			}
		}
	}
	m.mu.Unlock()

	// 1. Ensure group nasusers exists and active valid users are members
	_, _ = m.execCmd(5*time.Second, "groupadd", "-f", "nasusers")
	for _, u := range activeValidUsers {
		ctxId, cancelId := context.WithTimeout(context.Background(), 3*time.Second)
		err := exec.CommandContext(ctxId, "id", u).Run()
		cancelId()
		if err != nil {
			nologin := "/usr/sbin/nologin"
			if _, statErr := os.Stat(nologin); statErr != nil {
				nologin = "/bin/false"
			}
			_, _ = m.execCmd(5*time.Second, "useradd", "-M", "-s", nologin, "-G", "nasusers", "-c", "NAS Storage User", u)
		} else {
			_, _ = runCmdWithTimeout(5*time.Second, "usermod", "-aG", "nasusers", u)
		}
	}

	// 2. Ensure parent dirs under /mnt are traversable (+x only; never strip parent share write bits!)
	m.ensureAncestorsTraversable(sharePath)

	// 2.5 Lift restrictive ZFS ACLs only on the specific dataset backing sharePath (never pool-wide)
	cleanPath := filepath.ToSlash(sharePath)
	m.applyZfsPosixAclForPath(cleanPath)

	m.permMu.Lock()
	pgDirs := m.detectPostgresDirs(sharePath)
	if primaryUser != "root" {
		_, _ = m.execCmd(15*time.Second, "chown", "-R", primaryUser+":nasusers", sharePath)
	} else {
		_, _ = m.execCmd(15*time.Second, "chgrp", "-R", "nasusers", sharePath)
	}
	switch {
	case isReadOnly:
		_, _ = m.execCmd(15*time.Second, "chmod", "-R", "a+rX,go-w", sharePath)
		_, _ = m.execCmd(15*time.Second, "find", sharePath, "-type", "d", "-exec", "chmod", "0755", "{}", "+")
	case isGuest:
		_, _ = m.execCmd(15*time.Second, "chmod", "-R", "a+rwX", sharePath)
		_, _ = m.execCmd(15*time.Second, "find", sharePath, "-type", "d", "-exec", "chmod", "2777", "{}", "+")
	default:
		_, _ = m.execCmd(15*time.Second, "chmod", "-R", "ug+rwX,o-w", sharePath)
		_, _ = m.execCmd(15*time.Second, "find", sharePath, "-type", "d", "-exec", "chmod", "2775", "{}", "+")
	}
	m.restorePostgresDirs(pgDirs)
	m.permMu.Unlock()

	// Touch path and reload Samba config without restarting smbd processes
	_, _ = m.execCmd(5*time.Second, "touch", sharePath)
	_, _ = m.execCmd(5*time.Second, "smbcontrol", "all", "reload-config")

	return nil
}

// FixNfsPermissions applies appropriate ownership and permissions on the NFS export path.
func (m *Manager) FixNfsPermissions(path string) error {
	cleanPath := filepath.ToSlash(filepath.Clean(path))
	m.mu.RLock()
	var exp *NfsExport
	for p, e := range m.nfsExports {
		if filepath.Clean(p) == filepath.Clean(cleanPath) {
			exp = e
			cleanPath = filepath.ToSlash(p)
			break
		}
	}
	if exp == nil {
		m.mu.RUnlock()
		return fmt.Errorf("NFS export '%s' not found", path)
	}
	if m.mockMode {
		m.mu.RUnlock()
		return nil
	}
	isReadOnly := exp.ReadOnly
	primaryUser := "root"
	for u := range m.users {
		if u != "" && u != "root" && u != "admin" {
			primaryUser = u
			break
		}
	}
	if primaryUser == "root" && len(m.users) > 0 {
		for u := range m.users {
			if u != "" && u != "root" {
				primaryUser = u
				break
			}
		}
	}
	m.mu.RUnlock()

	// 1. Ensure group nasusers exists
	_, _ = m.execCmd(5*time.Second, "groupadd", "-f", "nasusers")

	// 2. Ensure parent dirs under /mnt are traversable (+x only; never strip parent share write bits)
	m.ensureAncestorsTraversable(cleanPath)

	// 2.5 Lift restrictive ZFS ACLs only on the specific dataset backing cleanPath (never pool-wide)
	m.applyZfsPosixAclForPath(cleanPath)

	m.permMu.Lock()
	pgDirs := m.detectPostgresDirs(cleanPath)
	if primaryUser != "root" {
		_, _ = m.execCmd(15*time.Second, "chown", "-R", primaryUser+":nasusers", cleanPath)
	} else {
		_, _ = m.execCmd(15*time.Second, "chgrp", "-R", "nasusers", cleanPath)
	}

	// 4. Respect ReadOnly flag when setting permissions
	if isReadOnly {
		_, _ = m.execCmd(15*time.Second, "chmod", "-R", "a+rX,go-w", cleanPath)
		_, _ = m.execCmd(15*time.Second, "find", cleanPath, "-type", "d", "-exec", "chmod", "0755", "{}", "+")
	} else {
		_, _ = m.execCmd(15*time.Second, "chmod", "-R", "a+rwX", cleanPath)
		_, _ = m.execCmd(15*time.Second, "find", cleanPath, "-type", "d", "-exec", "chmod", "2777", "{}", "+")
	}
	m.restorePostgresDirs(pgDirs)
	m.permMu.Unlock()

	// 5. Touch directory and notify NFS + Samba
	_, _ = m.execCmd(5*time.Second, "touch", cleanPath)
	_, _ = m.execCmd(10*time.Second, "exportfs", "-ra")
	_, _ = m.execCmd(5*time.Second, "smbcontrol", "all", "reload-config")

	return nil
}

func (m *Manager) removeUserFromAllSharesLocked(username string) {
	modifiedAny := false
	for _, s := range m.smbShares {
		if s == nil {
			continue
		}
		hadExplicitUsers := len(s.ValidUsers) > 0 || len(s.ReadOnlyUsers) > 0
		removed := false
		var keptRW []string
		for _, u := range s.ValidUsers {
			if strings.EqualFold(strings.TrimSpace(u), username) {
				removed = true
			} else {
				keptRW = append(keptRW, u)
			}
		}
		var keptRO []string
		for _, u := range s.ReadOnlyUsers {
			if strings.EqualFold(strings.TrimSpace(u), username) {
				removed = true
			} else {
				keptRO = append(keptRO, u)
			}
		}
		if strings.EqualFold(strings.TrimSpace(s.ForceUser), username) {
			s.ForceUser = ""
			removed = true
		}
		if removed {
			if hadExplicitUsers && !s.GuestOk && len(keptRW) == 0 && len(keptRO) == 0 {
				// Keep private share restricted (root-only) instead of widening to @nasusers!
				keptRW = []string{"root"}
			}
			s.ValidUsers = keptRW
			s.ReadOnlyUsers = keptRO
			modifiedAny = true
			if !m.mockMode && m.sambaConfDir != "" {
				confPath := filepath.Join(m.sambaConfDir, fmt.Sprintf("%s.conf", s.Name))
				tmpPath := confPath + ".tmp"
				if err := os.WriteFile(tmpPath, []byte(m.generateSmbConfig(s)), 0644); err == nil {
					_ = os.Rename(tmpPath, confPath)
				}
			}
		}
	}
	if modifiedAny && !m.mockMode {
		_ = m.syncSambaMasterConfig()
	}
}

func (m *Manager) applyZfsPosixAclForPath(sharePath string) {
	slashPath := strings.TrimRight(filepath.ToSlash(filepath.Clean(sharePath)), "/")
	if !strings.HasPrefix(slashPath, "/") || slashPath == "/" {
		return
	}
	targetDataset := ""
	if out, err := m.execCmd(5*time.Second, "zfs", "list", "-H", "-t", "filesystem", "-o", "name,mountpoint"); err == nil && len(out) > 0 {
		bestLen := -1
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) < 2 {
				continue
			}
			dsName := strings.TrimSpace(fields[0])
			mp := strings.TrimRight(strings.TrimSpace(fields[1]), "/")
			if !strings.HasPrefix(mp, "/") || mp == "" {
				continue
			}
			if (slashPath == mp || strings.HasPrefix(slashPath, mp+"/")) && len(mp) > bestLen {
				bestLen = len(mp)
				targetDataset = dsName
			}
		}
	}
	if targetDataset == "" && strings.HasPrefix(slashPath, "/mnt/") {
		rel := strings.Trim(strings.TrimPrefix(slashPath, "/mnt/"), "/")
		if rel != "" {
			parts := strings.Split(rel, "/")
			for i := len(parts); i >= 1; i-- {
				candidate := strings.Join(parts[:i], "/")
				if _, err := m.execCmd(3*time.Second, "zfs", "list", "-H", "-o", "name", candidate); err == nil {
					targetDataset = candidate
					break
				}
			}
		}
	}
	if targetDataset == "" {
		return
	}
	_, _ = m.execCmd(5*time.Second, "zfs", "set", "acltype=posix", targetDataset)
	_, _ = m.execCmd(5*time.Second, "zfs", "set", "aclmode=discard", targetDataset)
	_, _ = m.execCmd(5*time.Second, "zfs", "set", "aclinherit=passthrough", targetDataset)
}

type postgresDirOwner struct {
	path      string
	ownerSpec string
}

func (m *Manager) detectPostgresDirs(rootPath string) []postgresDirOwner {
	cleanRoot := filepath.Clean(rootPath)
	info, err := os.Stat(cleanRoot)
	if err != nil || !info.IsDir() {
		return nil
	}

	var results []postgresDirOwner
	var scan func(dir string, depth int)
	scan = func(dir string, depth int) {
		if depth > 3 {
			return
		}
		if st, err := os.Stat(filepath.Join(dir, "PG_VERSION")); err == nil && !st.IsDir() {
			ownerSpec := "70:70"
			if out, err := m.execCmd(3*time.Second, "stat", "-c", "%u:%g", dir); err == nil {
				spec := strings.TrimSpace(string(out))
				if spec != "" && !strings.HasPrefix(spec, "0:") {
					ownerSpec = spec
				}
			}
			results = append(results, postgresDirOwner{path: dir, ownerSpec: ownerSpec})
			return
		}
		if depth == 3 {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if name == ".zfs" || name == ".git" {
				continue
			}
			scan(filepath.Join(dir, name), depth+1)
		}
	}
	scan(cleanRoot, 0)
	return results
}

func (m *Manager) restorePostgresDirs(dirs []postgresDirOwner) {
	for _, pg := range dirs {
		if pg.path == "" {
			continue
		}
		owner := pg.ownerSpec
		if owner == "" {
			owner = "70:70"
		}
		_, _ = m.execCmd(15*time.Second, "chown", "-R", owner, pg.path)
		_, _ = m.execCmd(15*time.Second, "chmod", "-R", "u=rwX,go=", pg.path)
		_, _ = m.execCmd(5*time.Second, "chmod", "0700", pg.path)
	}
}
