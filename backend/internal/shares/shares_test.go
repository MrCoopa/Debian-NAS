package shares

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGenerateSmbConfig(t *testing.T) {
	m := NewManager(true, "", "")
	share := &SmbShare{
		Name:        "TestShare",
		Path:        "/mnt/DATA/test",
		Comment:     "Test share comment",
		ReadOnly:    false,
		GuestOk:     false,
		TimeMachine: true,
		ValidUsers:  []string{"niklas", "milena"},
		Enabled:     true,
	}

	conf := m.generateSmbConfig(share)

	if !strings.Contains(conf, "[TestShare]") {
		t.Errorf("expected [TestShare] in config, got:\n%s", conf)
	}
	if !strings.Contains(conf, "path = /mnt/DATA/test") {
		t.Errorf("expected path in config, got:\n%s", conf)
	}
	if !strings.Contains(conf, "read only = no") {
		t.Errorf("expected read only = no, got:\n%s", conf)
	}
	if !strings.Contains(conf, "fruit:time machine = yes") {
		t.Errorf("expected fruit:time machine = yes, got:\n%s", conf)
	}
	if !strings.Contains(conf, "valid users = niklas milena") {
		t.Errorf("expected valid users, got:\n%s", conf)
	}
	if !strings.Contains(conf, "write list = niklas milena") {
		t.Errorf("expected write list, got:\n%s", conf)
	}
	if strings.Contains(conf, "inherit permissions = yes") {
		t.Errorf("inherit permissions = yes overrides force create/directory mode and must not be emitted:\n%s", conf)
	}
	if strings.Contains(conf, "fruit:aapl = yes") {
		t.Errorf("fruit:aapl = yes belongs in [global], not share section:\n%s", conf)
	}
	for _, globalOnly := range []string{"kernel oplocks =", "change notify =", "kernel change notify ="} {
		if strings.Contains(conf, globalOnly) {
			t.Errorf("global-only Samba directive %q must not be emitted inside share section:\n%s", globalOnly, conf)
		}
	}
	for _, syncOnly := range []string{"durable handles = no", "sync always = yes", "use sendfile = no"} {
		if strings.Contains(conf, syncOnly) {
			t.Errorf("standard share without ImmediateSync must not emit %q:\n%s", syncOnly, conf)
		}
	}
	if !strings.Contains(conf, "fruit:metadata = stream") {
		t.Errorf("expected fruit:metadata = stream for Time Machine share:\n%s", conf)
	}
	if !strings.Contains(conf, "directory mask = 2775") {
		t.Errorf("expected directory mask = 2775, got:\n%s", conf)
	}

	guestConf := m.generateSmbConfig(&SmbShare{Name: "Public", Path: "/mnt/DATA/pub", GuestOk: true})
	if strings.Contains(guestConf, "force user = root") || !strings.Contains(guestConf, "force user = nobody") {
		t.Errorf("guest share must use 'force user = nobody' instead of root, got:\n%s", guestConf)
	}
}

func TestSmbShareReadOnly(t *testing.T) {
	m := NewManager(true, "", "")
	share := &SmbShare{
		Name:     "ReadOnlyShare",
		Path:     "/mnt/DATA/ro",
		ReadOnly: true,
	}

	conf := m.generateSmbConfig(share)
	if !strings.Contains(conf, "read only = yes") {
		t.Errorf("expected read only = yes, got:\n%s", conf)
	}
	if strings.Contains(conf, "write list =") {
		t.Errorf("read-only share must not emit write list, got:\n%s", conf)
	}
}

func TestNormalizeMainSmbConf_KeepsGlobalIntact(t *testing.T) {
	debianDefault := `[global]
   workgroup = WORKGROUP
   include = /etc/samba/nas-shares.conf
   passdb backend = tdbsam
   obey pam restrictions = yes
   map to guest = bad user

[homes]
   comment = Home Directories
   read only = yes
`
	normalized := normalizeMainSmbConf(debianDefault)

	globalPos := strings.Index(normalized, "[global]")
	passdbPos := strings.Index(normalized, "passdb backend = tdbsam")
	includePos := strings.Index(normalized, "include = /etc/samba/nas-shares.conf")
	homesPos := strings.Index(normalized, "[homes]")

	if globalPos == -1 || passdbPos == -1 || includePos == -1 || homesPos == -1 {
		t.Fatalf("missing expected section in normalized smb.conf:\n%s", normalized)
	}
	if !(globalPos < passdbPos && passdbPos < includePos && includePos < homesPos) {
		t.Fatalf("invalid ordering in smb.conf (global < passdb < include < homes required):\n%s", normalized)
	}
	if strings.Count(normalized, "include = /etc/samba/nas-shares.conf") != 1 {
		t.Fatalf("expected exactly 1 include line, got:\n%s", normalized)
	}
	if !strings.Contains(normalized, "map to guest = Bad User") {
		t.Fatalf("expected 'map to guest = Bad User' in [global] so Windows Explorer can browse \\\\debian-nas root shares via IPC$, got:\n%s", normalized)
	}
	for _, wantGlobal := range []string{"change notify = yes", "kernel change notify = yes", "kernel oplocks = no"} {
		if !strings.Contains(normalized, wantGlobal) {
			t.Fatalf("expected global-only directive %q in [global], got:\n%s", wantGlobal, normalized)
		}
	}
	// Idempotency check
	secondPass := normalizeMainSmbConf(normalized)
	if secondPass != normalized {
		t.Fatalf("normalizeMainSmbConf not idempotent:\nfirst:\n%s\nsecond:\n%s", normalized, secondPass)
	}
}

func TestShareRollbackSync_MatchingAndLifecycleCommands(t *testing.T) {
	if !PathOverlapsMount("/mnt/Docker/Share", "/mnt/Docker") {
		t.Fatal("expected /mnt/Docker/Share to overlap mountpoint /mnt/Docker")
	}
	if !PathOverlapsMount("/mnt/Docker", "/mnt/Docker/Share") {
		t.Fatal("expected /mnt/Docker share on pool root to overlap child dataset /mnt/Docker/Share")
	}
	if PathOverlapsMount("/mnt/Other/Share", "/mnt/Docker") {
		t.Fatal("unexpected overlap for unrelated pool")
	}

	m := NewManager(true, "", "")
	m.smbShares = map[string]*SmbShare{
		"ShareRoot":  {Name: "ShareRoot", Path: "/mnt/Docker", Enabled: true},
		"ShareChild": {Name: "ShareChild", Path: "/mnt/Docker/Data", Enabled: true},
		"Unrelated":  {Name: "Unrelated", Path: "/mnt/Other", Enabled: true},
	}
	m.nfsExports = map[string]*NfsExport{
		"/mnt/Docker/Data": {Path: "/mnt/Docker/Data", Enabled: true},
	}

	smbNames, hasNfs := m.SharesMatchingMountpoints([]string{"/mnt/Docker", "/mnt/Docker/Data"})
	if !reflect.DeepEqual(smbNames, []string{"ShareChild", "ShareRoot"}) {
		t.Fatalf("SharesMatchingMountpoints smbNames = %v, want [ShareChild ShareRoot]", smbNames)
	}
	if !hasNfs {
		t.Fatal("expected hasNfs = true for matching export")
	}

	// Simulate Linux command execution using injected runCmd (share directories skipped cleanly when non-existent/RO).
	var cmds []string
	m.mockMode = false
	m.runCmd = func(timeout time.Duration, name string, args ...string) ([]byte, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return nil, nil
	}

	m.ReleaseShareConnections(smbNames)
	m.RefreshSharesAfterRollback(smbNames, hasNfs)

	wantSubstrings := []string{
		"smbcontrol smbd close-share ShareChild",
		"smbcontrol smbd close-share ShareRoot",
		"smbcontrol all reload-config",
		"systemctl reload-or-restart smbd",
		"exportfs -ra",
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range wantSubstrings {
		if !strings.Contains(joined, want) {
			t.Errorf("expected command %q in rollback share lifecycle, got:\n%s", want, joined)
		}
	}
}

func TestFixNfsPermissions(t *testing.T) {
	m := NewManager(true, "", "")
	m.nfsExports = map[string]*NfsExport{
		"/mnt/DATA/NfsShare": {Path: "/mnt/DATA/NfsShare", Enabled: true},
	}

	// 1. Mock mode returns nil
	if err := m.FixNfsPermissions("/mnt/DATA/NfsShare"); err != nil {
		t.Fatalf("expected nil in mock mode, got: %v", err)
	}

	// 2. Non-existent export returns error
	if err := m.FixNfsPermissions("/mnt/DATA/NonExistent"); err == nil {
		t.Fatal("expected error for non-existent NFS export, got nil")
	}

	// 3. Test simulated Linux command execution
	var cmds []string
	m.mockMode = false
	m.runCmd = func(timeout time.Duration, name string, args ...string) ([]byte, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	m.users = map[string]StorageUser{"niklas": {Username: "niklas", Role: "user"}}

	if err := m.FixNfsPermissions("/mnt/DATA/NfsShare"); err != nil {
		t.Fatalf("expected nil with simulated runCmd, got: %v", err)
	}

	joined := strings.Join(cmds, "\n")
	wantCmds := []string{
		"groupadd -f nasusers",
		"chown -R niklas:nasusers /mnt/DATA/NfsShare",
		"chmod -R a+rwX /mnt/DATA/NfsShare",
		"find /mnt/DATA/NfsShare -type d -exec chmod 2777 {} +",
		"exportfs -ra",
		"smbcontrol all reload-config",
	}
	for _, want := range wantCmds {
		if !strings.Contains(joined, want) {
			t.Errorf("expected command %q in FixNfsPermissions, got:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "zfs inherit -r aclmode DATA") {
		t.Errorf("FixNfsPermissions must not reset ACLs recursively across the entire pool DATA, got:\n%s", joined)
	}
}

func TestDeleteUser_RemovesFromSharesAndMultiClientNfsParser(t *testing.T) {
	m := NewManager(true, "", "")
	if err := m.DeleteUser("milena"); err != nil {
		t.Fatalf("DeleteUser(milena) failed: %v", err)
	}
	shares, _ := m.ListSmb()
	for _, s := range shares {
		for _, u := range s.ValidUsers {
			if strings.EqualFold(u, "milena") {
				t.Fatalf("expected deleted user 'milena' to be removed from share %s ValidUsers, got %v", s.Name, s.ValidUsers)
			}
		}
	}

	// Test multi-client NFS export line parser
	exp := parseNfsExportLine("/mnt/DATA/Backup 192.168.1.0/24(rw,sync,no_subtree_check) 192.168.2.0/24(rw,sync,no_subtree_check)")
	if exp == nil || exp.AllowedClients != "192.168.1.0/24 192.168.2.0/24" {
		t.Fatalf("expected both NFS clients to be preserved, got %+v", exp)
	}
	expMixed := parseNfsExportLine("/mnt/DATA/Mixed 192.168.1.0/24(rw,sync) 10.0.0.0/8(ro,sync)")
	if expMixed == nil || expMixed.AllowedClients != "192.168.1.0/24(rw,sync) 10.0.0.0/8(ro,sync)" {
		t.Fatalf("expected mixed-option NFS clients to be preserved verbatim, got %+v", expMixed)
	}
}

func TestSecurity_VerifyUserPasswordAndPrivateShareDeletion(t *testing.T) {
	m := NewManager(true, "", "")
	if err := m.CreateUser("alice", "AliceSecret99!", "user"); err != nil {
		t.Fatalf("CreateUser(alice) failed: %v", err)
	}

	// Regular SMB user password MUST NOT authenticate admin or root
	if _, _, match := m.VerifyUserPassword("admin", "AliceSecret99!"); match {
		t.Fatal("CRITICAL: regular SMB user password authenticated admin!")
	}
	if _, _, match := m.VerifyUserPassword("root", "AliceSecret99!"); match {
		t.Fatal("CRITICAL: regular SMB user password authenticated root!")
	}

	// Private share restricted exclusively to alice
	if err := m.SaveSmb(&SmbShare{
		Name:       "AlicePrivate",
		Path:       "/mnt/DATA/alice",
		ValidUsers: []string{"alice"},
		Enabled:    true,
	}); err != nil {
		t.Fatalf("SaveSmb failed: %v", err)
	}

	// Deleting alice MUST NOT widen AlicePrivate to @nasusers!
	if err := m.DeleteUser("alice"); err != nil {
		t.Fatalf("DeleteUser(alice) failed: %v", err)
	}
	conf := m.generateSmbConfig(m.smbShares["AlicePrivate"])
	if strings.Contains(conf, "@nasusers") {
		t.Fatalf("CRITICAL: deleting last user widened private share to @nasusers!\n%s", conf)
	}
	if !strings.Contains(conf, "valid users = root") {
		t.Fatalf("expected private share to lock down to root, got:\n%s", conf)
	}
}

func TestNfsSave_CommaClientsAndSymmetricReadOnlyToggle(t *testing.T) {
	m := NewManager(true, "", "")

	// 1. Comma-separated clients with per-client options inside parentheses must not split inside ()
	exp := &NfsExport{
		Path:           "/mnt/DATA/nfs-multi",
		AllowedClients: "192.168.1.10(rw,sync), 192.168.1.20(ro,sync)",
		Options:        "ro,sync,no_subtree_check",
		ReadOnly:       false, // toggling back from ro -> rw!
	}
	if err := m.SaveNfs(exp); err != nil {
		t.Fatalf("SaveNfs with per-client options failed: %v", err)
	}
	if exp.AllowedClients != "192.168.1.10(rw,sync) 192.168.1.20(ro,sync)" {
		t.Fatalf("unexpected AllowedClients: %q", exp.AllowedClients)
	}
	if !strings.HasPrefix(exp.Options, "rw,") {
		t.Fatalf("expected ReadOnly=false to toggle ro back to rw, got Options=%q", exp.Options)
	}
	if !exp.Enabled {
		t.Fatal("expected SaveNfs to default Enabled=true")
	}

	// 2. parseSmbConfigFile must handle writable = no and skip comments
	tmpConf := filepath.Join(t.TempDir(), "ro.conf")
	raw := "# read only = no\n[ro]\n  path = /mnt/DATA/ro\n  writable = no\n  guest ok = true\n"
	if err := os.WriteFile(tmpConf, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	parsed := m.parseSmbConfigFile(tmpConf, "ro")
	if parsed == nil || !parsed.ReadOnly || !parsed.GuestOk {
		t.Fatalf("expected ReadOnly=true and GuestOk=true from writable=no/guest ok=true, got %+v", parsed)
	}
}

func TestEnterpriseSmbGlobalConfig(t *testing.T) {
	cfg, err := NormalizeSmbGlobalConfig(SmbGlobalConfig{
		Workgroup:       "office-net",
		NetbiosName:     "nas-hq",
		ServerString:    "Office ZFS Server",
		MinProtocol:     "NT1",
		Ntlmv1Auth:      false, // NT1 should auto-enable NTLMv1
		ServerSigning:   "mandatory",
		SmbEncryption:   "desired",
		LocalMaster:     true,
		EnableWsdd:      true,
		AppleExtensions: true,
	})
	if err != nil {
		t.Fatalf("NormalizeSmbGlobalConfig failed: %v", err)
	}
	if cfg.Workgroup != "OFFICE-NET" {
		t.Fatalf("expected uppercase WORKGROUP OFFICE-NET, got %q", cfg.Workgroup)
	}
	if cfg.NetbiosName != "NAS-HQ" {
		t.Fatalf("expected uppercase NetBIOS name NAS-HQ, got %q", cfg.NetbiosName)
	}
	if !cfg.Ntlmv1Auth {
		t.Fatal("expected MinProtocol=NT1 to auto-enable Ntlmv1Auth for legacy SMB1 scanners")
	}

	raw := "[global]\n   workgroup = WORKGROUP\n   passdb backend = tdbsam\n\n[homes]\n   read only = yes\n"
	norm1 := normalizeMainSmbConfWithConfig(raw, cfg)
	for _, want := range []string{
		"workgroup = OFFICE-NET",
		"netbios name = NAS-HQ",
		"server string = Office ZFS Server",
		"server min protocol = NT1",
		"ntlm auth = ntlmv1-permitted",
		"server signing = mandatory",
		"smb encrypt = desired",
		"local master = yes",
	} {
		if !strings.Contains(norm1, want) {
			t.Errorf("expected %q in normalized [global], got:\n%s", want, norm1)
		}
	}
	norm2 := normalizeMainSmbConfWithConfig(norm1, cfg)
	if norm1 != norm2 {
		t.Fatalf("normalizeMainSmbConfWithConfig not idempotent:\n1:\n%s\n2:\n%s", norm1, norm2)
	}

	// Reject invalid workgroup characters
	if _, err := NormalizeSmbGlobalConfig(SmbGlobalConfig{Workgroup: "BAD\nINJECT"}); err == nil {
		t.Fatal("expected error for invalid workgroup with newline")
	}
}

func TestEnterpriseSmbSharePresetsAndRoundTrip(t *testing.T) {
	m := NewManager(true, "", "")
	bFalse := false

	// 1. Scanner preset share with IP restriction, ForceUser, RW + RO users, RecycleBin
	scannerShare := &SmbShare{
		Name:          "Scans",
		Path:          "/mnt/DATA/Scans",
		Comment:       "Brother & Kyocera MFP Scans",
		Preset:        "scanner",
		ValidUsers:    []string{"scanner", "niklas"},
		ReadOnlyUsers: []string{"milena", "niklas"}, // niklas in RW should be deduplicated out of RO
		ForceUser:     "niklas",
		HostsAllow:    "192.168.2.50, 192.168.2.0/24",
		RecycleBin:    true,
		VetoFiles:     true,
		Browseable:    &bFalse,
		Disabled:      true,
	}
	if err := m.SaveSmb(scannerShare); err != nil {
		t.Fatalf("SaveSmb(scannerShare) failed: %v", err)
	}

	conf := m.generateSmbConfig(scannerShare)
	for _, want := range []string{
		"# nas_preset = scanner",
		"available = no",
		"browseable = no",
		"oplocks = no",
		"level2 oplocks = no",
		"durable handles = no",
		"strict sync = yes",
		"sync always = yes",
		"aio write size = 0",
		"aio read size = 0",
		"use sendfile = no",
		"smb encrypt = off",
		"hosts allow = 192.168.2.50 192.168.2.0/24",
		"force user = niklas",
		"valid users = scanner niklas milena",
		"write list = scanner niklas",
		"read list = milena",
		"vfs objects = recycle",
		"veto files = /._*/.DS_Store/Thumbs.db/desktop.ini/",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("expected %q in scanner share config, got:\n%s", want, conf)
		}
	}

	// Round-trip parseSmbConfigFile
	tmpConf := filepath.Join(t.TempDir(), "Scans.conf")
	if err := os.WriteFile(tmpConf, []byte(conf), 0644); err != nil {
		t.Fatal(err)
	}
	parsed := m.parseSmbConfigFile(tmpConf, "Scans")
	if parsed == nil {
		t.Fatal("parseSmbConfigFile returned nil")
	}
	if parsed.Preset != "scanner" || !parsed.Disabled || parsed.IsBrowseable() || !parsed.ImmediateSync {
		t.Fatalf("unexpected preset/disabled/browseable/immediate_sync round-trip: %+v", parsed)
	}

	// 1b. Default share with ImmediateSync enabled (e.g. Paperless-ngx Docker consume bind-mount)
	consumeShare := &SmbShare{
		Name:          "paperless-consume",
		Path:          "/mnt/SSD-MIRROR/paperless-ngx/consume",
		Preset:        "default",
		ImmediateSync: true,
	}
	if err := m.SaveSmb(consumeShare); err != nil {
		t.Fatalf("SaveSmb(consumeShare) failed: %v", err)
	}
	consumeConf := m.generateSmbConfig(consumeShare)
	for _, want := range []string{
		"oplocks = no",
		"level2 oplocks = no",
		"durable handles = no",
		"strict sync = yes",
		"sync always = yes",
		"aio write size = 0",
		"aio read size = 0",
		"use sendfile = no",
	} {
		if !strings.Contains(consumeConf, want) {
			t.Errorf("expected %q in immediate_sync share config, got:\n%s", want, consumeConf)
		}
	}
	for _, globalOnly := range []string{"kernel oplocks =", "change notify =", "kernel change notify ="} {
		if strings.Contains(consumeConf, globalOnly) {
			t.Errorf("global-only directive %q must not be emitted in immediate_sync share config:\n%s", globalOnly, consumeConf)
		}
	}
	if !parsed.RecycleBin || !parsed.VetoFiles || parsed.SmbEncrypt != "off" {
		t.Fatalf("unexpected VFS/encrypt round-trip: %+v", parsed)
	}
	if parsed.ForceUser != "niklas" || parsed.HostsAllow != "192.168.2.50 192.168.2.0/24" {
		t.Fatalf("unexpected ForceUser/HostsAllow round-trip: %+v", parsed)
	}
	if !reflect.DeepEqual(parsed.ValidUsers, []string{"scanner", "niklas"}) {
		t.Fatalf("unexpected RW ValidUsers round-trip: %v", parsed.ValidUsers)
	}
	if !reflect.DeepEqual(parsed.ReadOnlyUsers, []string{"milena"}) {
		t.Fatalf("unexpected RO ReadOnlyUsers round-trip: %v", parsed.ReadOnlyUsers)
	}

	// 2. Combined TimeMachine + RecycleBin + Private preset must emit a single vfs objects line
	tmPriv := &SmbShare{
		Name:        "MacBackup",
		Path:        "/mnt/DATA/MacBackup",
		Preset:      "private",
		TimeMachine: true,
		RecycleBin:  true,
		ValidUsers:  []string{"niklas"},
	}
	if err := m.SaveSmb(tmPriv); err != nil {
		t.Fatalf("SaveSmb(tmPriv) failed: %v", err)
	}
	tmConf := m.generateSmbConfig(tmPriv)
	if strings.Count(tmConf, "vfs objects =") != 1 {
		t.Fatalf("expected single combined vfs objects line, got:\n%s", tmConf)
	}
	if !strings.Contains(tmConf, "vfs objects = catia fruit streams_xattr recycle") {
		t.Fatalf("expected combined vfs objects = catia fruit streams_xattr recycle, got:\n%s", tmConf)
	}
	if !strings.Contains(tmConf, "access based share enum = yes") || !strings.Contains(tmConf, "directory mask = 2770") {
		t.Fatalf("expected private preset ABE + 2770 mask, got:\n%s", tmConf)
	}
}

func TestEnterpriseNfsGlobalConfigAndExports(t *testing.T) {
	cfg, err := NormalizeNfsGlobalConfig(NfsGlobalConfig{
		EnableV3:   true,
		EnableV4:   true,
		EnableV41:  true,
		EnableV42:  true,
		Threads:    16,
		UdpEnabled: false,
		ManageGids: true,
		BindIP:     "192.168.2.199",
	})
	if err != nil {
		t.Fatalf("NormalizeNfsGlobalConfig failed: %v", err)
	}
	existing := "[general]\npipefs-directory=/run/rpc_pipefs\n\n[nfsd]\nthreads = 8\n"
	rendered1 := renderNfsConf(existing, cfg)
	for _, want := range []string{
		"[general]",
		"[nfsd]",
		"threads = 16",
		"vers3 = y",
		"vers4.2 = y",
		"host = 192.168.2.199",
		"[mountd]",
		"manage-gids = y",
	} {
		if !strings.Contains(rendered1, want) {
			t.Errorf("expected %q in rendered /etc/nfs.conf, got:\n%s", want, rendered1)
		}
	}
	if rendered2 := renderNfsConf(rendered1, cfg); rendered2 != rendered1 {
		t.Fatalf("renderNfsConf not idempotent:\n1:\n%s\n2:\n%s", rendered1, rendered2)
	}
	if _, err := NormalizeNfsGlobalConfig(NfsGlobalConfig{EnableV3: false, EnableV4: false, Threads: 8}); err == nil {
		t.Fatal("expected error when both NFSv3 and NFSv4 are disabled")
	}

	// Structured NFS export options -> kernel options & parse round-trip
	m := NewManager(true, "", "")
	exp := &NfsExport{
		Path:           "/mnt/DATA/ProxmoxVMs",
		Comment:        "Proxmox VE Cluster Storage",
		Preset:         "proxmox",
		AllowedClients: "192.168.2.0/24",
		SyncMode:       "sync",
		SquashMode:     "all_squash",
		AnonUid:        "1000",
		AnonGid:        "1000",
		Security:       "krb5p",
		Crossmnt:       true,
		InsecurePorts:  true,
	}
	if err := m.SaveNfs(exp); err != nil {
		t.Fatalf("SaveNfs failed: %v", err)
	}
	for _, want := range []string{"rw", "sync", "no_subtree_check", "all_squash", "crossmnt", "insecure", "sec=krb5p", "anonuid=1000", "anongid=1000"} {
		if !strings.Contains(exp.Options, want) {
			t.Errorf("expected %q in generated NFS options %q", want, exp.Options)
		}
	}
	parsed := parseNfsExportLine(exp.Path + " " + exp.AllowedClients + "(" + exp.Options + ")")
	if parsed == nil || parsed.SquashMode != "all_squash" || parsed.Security != "krb5p" || !parsed.Crossmnt || !parsed.InsecurePorts || parsed.AnonUid != "1000" {
		t.Fatalf("unexpected NFS round-trip parse: %+v", parsed)
	}
}

func TestParseSmbstatusJSONAndText(t *testing.T) {
	jsonRaw := `{
  "sessions": {
    "101": {
      "session_id": "101",
      "server_id": {"pid": "4218"},
      "username": "niklas",
      "groupname": "nasusers",
      "remote_machine": "192.168.2.42",
      "hostname": "DESKTOP-WORK",
      "session_dialect": "SMB3_11",
      "encryption": {"cipher": "AES-128-GCM"},
      "signing": {"cipher": "AES-128-GMAC"}
    }
  },
  "tcons": {
    "201": {
      "service": "Niklas",
      "session_id": "101",
      "connected_at": "2026-12-07T09:00:00Z"
    }
  },
  "open_files": {
    "/mnt/DATA/Fileshare/Niklas/report.pdf": {
      "filename": "report.pdf",
      "opens": {
        "1": {"server_id": {"pid": "4218"}}
      }
    }
  }
}`
	sessions, err := parseSmbstatusJSON([]byte(jsonRaw))
	if err != nil {
		t.Fatalf("parseSmbstatusJSON failed: %v", err)
	}
	if len(sessions) != 1 || sessions[0].PID != "4218" || sessions[0].Share != "Niklas" || sessions[0].Encryption != "AES-128-GCM" {
		t.Fatalf("unexpected parsed JSON SMB session: %+v", sessions)
	}
	if len(sessions[0].OpenFiles) != 1 || sessions[0].OpenFiles[0] != "report.pdf" {
		t.Fatalf("expected open file report.pdf, got %v", sessions[0].OpenFiles)
	}

	textRaw := "PID     Username     Group        Machine                                   Protocol Version\n------------------------------------------------------------------------------------------\n4309    scanner      nasusers     192.168.2.50 (ipv4:192.168.2.50:51234)   SMB2_10\n"
	textSess := parseSmbstatusText(textRaw)
	if len(textSess) != 1 || textSess[0].PID != "4309" || textSess[0].Username != "scanner" {
		t.Fatalf("unexpected parsed text SMB session: %+v", textSess)
	}
}

func TestTrueNASShareFeatures_ShadowCopyAuditRecyclePruneHomesAuxParams(t *testing.T) {
	m := NewManager(true, "", "")

	// 1. Auxiliary parameters security checks
	for _, bad := range []string{
		"[evilshare]\npath = /etc",
		"root preexec = /bin/sh -c id",
		"include = /tmp/evil.conf",
		"missing_equals_sign",
	} {
		if _, _, err := SanitizeSmbAuxParams(bad); err == nil {
			t.Errorf("expected SanitizeSmbAuxParams to reject %q", bad)
		}
	}
	auxLines, cleanAux, err := SanitizeSmbAuxParams("wide links = no\n# comment line\ndeadtime = 5\n")
	if err != nil || len(auxLines) != 2 || cleanAux != "wide links = no\ndeadtime = 5" {
		t.Fatalf("unexpected valid SanitizeSmbAuxParams result: lines=%v clean=%q err=%v", auxLines, cleanAux, err)
	}

	// 2. Global Multichannel, Homes, AuxParams + idempotency
	gCfg, err := NormalizeSmbGlobalConfig(SmbGlobalConfig{
		Workgroup:    "WORKGROUP",
		Multichannel: true,
		EnableHomes:  true,
		HomesPath:    "/mnt/DATA/homes",
		AuxParams:    "min receivefile size = 16384",
	})
	if err != nil {
		t.Fatalf("NormalizeSmbGlobalConfig failed: %v", err)
	}
	baseConf := "[global]\n   workgroup = WORKGROUP\n"
	once := normalizeMainSmbConfWithConfig(baseConf, gCfg)
	twice := normalizeMainSmbConfWithConfig(once, gCfg)
	if once != twice {
		t.Fatalf("normalizeMainSmbConfWithConfig with AuxParams/Multichannel not idempotent:\n1:\n%s\n2:\n%s", once, twice)
	}
	if !strings.Contains(once, "server multi channel support = yes") || !strings.Contains(once, "min receivefile size = 16384") {
		t.Fatalf("expected multichannel & global aux param in smb.conf, got:\n%s", once)
	}

	m.smbGlobal = gCfg
	homesConf := m.generateSmbHomesConfig()
	if !strings.Contains(homesConf, "[homes]") || !strings.Contains(homesConf, "path = /mnt/DATA/homes/%S") || !strings.Contains(homesConf, "valid users = %S") {
		t.Fatalf("unexpected [homes] block:\n%s", homesConf)
	}

	// 3. Per-share ShadowCopies, AuditLog, RecycleRetentionDays, AuxParams + round-trip
	sh := &SmbShare{
		Name:                 "TeamDocs",
		Path:                 "/mnt/DATA/Fileshare",
		ShadowCopies:         true,
		ShadowFormat:         "auto-%Y-%m-%d_%H-%M",
		RecycleBin:           true,
		RecycleRetentionDays: 30,
		AuditLog:             true,
		AuxParams:            "smb2 leases = no\nread raw = yes",
	}
	if err := m.SaveSmb(sh); err != nil {
		t.Fatalf("SaveSmb failed: %v", err)
	}
	conf := m.generateSmbConfig(sh)
	for _, want := range []string{
		"# nas_recycle_days = 30",
		"vfs objects = shadow_copy2 recycle full_audit",
		"shadow:snapdir = .zfs/snapshot",
		"shadow:snapdirseverywhere = yes",
		"shadow:format = auto-%Y-%m-%d_%H-%M",
		"full_audit:prefix = %u|%I|%S",
		"full_audit:success = openat pwrite renameat unlinkat mkdirat",
		"full_audit:failure = none",
		"# nas_aux_begin",
		"smb2 leases = no",
		"# nas_aux_end",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("expected %q in TeamDocs conf, got:\n%s", want, conf)
		}
	}

	tmpConf := filepath.Join(t.TempDir(), "TeamDocs.conf")
	if err := os.WriteFile(tmpConf, []byte(conf), 0644); err != nil {
		t.Fatal(err)
	}
	parsed := m.parseSmbConfigFile(tmpConf, "TeamDocs")
	if parsed == nil || !parsed.ShadowCopies || parsed.ShadowFormat != "auto-%Y-%m-%d_%H-%M" || !parsed.AuditLog || parsed.RecycleRetentionDays != 30 {
		t.Fatalf("unexpected ShadowCopies/Audit/RecycleDays round-trip: %+v", parsed)
	}
	if parsed.AuxParams != "smb2 leases = no\nread raw = yes" {
		t.Fatalf("unexpected AuxParams round-trip: %q", parsed.AuxParams)
	}

	// 4. Recycle Bin Auto-Purge
	shareDir := t.TempDir()
	recUserDir := filepath.Join(shareDir, ".recycle", "niklas")
	if err := os.MkdirAll(recUserDir, 0755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(recUserDir, "old.pdf")
	newFile := filepath.Join(recUserDir, "recent.pdf")
	_ = os.WriteFile(oldFile, []byte("old"), 0644)
	_ = os.WriteFile(newFile, []byte("new"), 0644)
	now := time.Now()
	_ = os.Chtimes(oldFile, now.Add(-45*24*time.Hour), now.Add(-45*24*time.Hour))
	_ = os.Chtimes(newFile, now.Add(-2*24*time.Hour), now.Add(-2*24*time.Hour))

	m.mu.Lock()
	m.smbShares["RecycleProbe"] = &SmbShare{
		Name:                 "RecycleProbe",
		Path:                 shareDir,
		RecycleBin:           true,
		RecycleRetentionDays: 30,
		Enabled:              true,
	}
	m.mu.Unlock()

	purged := m.PruneRecycleBins(now)
	if purged != 1 {
		t.Fatalf("expected 1 purged file, got %d", purged)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected expired old.pdf to be purged")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected recent.pdf to be kept: %v", err)
	}
}





