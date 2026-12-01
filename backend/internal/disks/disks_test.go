package disks

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskManager_OperationsAndSync(t *testing.T) {
	m := NewManager(true, "")

	disks, err := m.ListDisks()
	if err != nil || len(disks) == 0 {
		t.Fatalf("expected mock disks to be initialized: %v", err)
	}

	// Verify fields are synchronized for frontend contract
	for _, d := range disks {
		if d.Device == "" {
			t.Errorf("expected Device field to be populated for %s", d.Name)
		}
		if d.PowerState == "" {
			t.Errorf("expected PowerState field to be populated for %s", d.Name)
		}
		if d.Vendor == "" {
			t.Errorf("expected Vendor field to be populated for %s", d.Name)
		}
	}

	// Test SyncPoolMembership
	m.SyncPoolMembership(
		map[string]string{"sda": "TANK", "sdb": "TANK", "sdc": "NEWPOOL"},
		map[string]string{"sda": "mirror-0", "sdb": "mirror-0", "sdc": "stripe"},
	)

	disks, _ = m.ListDisks()
	var sdc, sdd, nvme0 *DiskInfo
	for _, d := range disks {
		switch d.Name {
		case "sdc":
			sdc = d
		case "sdd":
			sdd = d
		case "nvme0n1":
			nvme0 = d
		}
	}
	if sdc == nil || sdc.ZfsPool != "NEWPOOL" || sdc.Pool != "NEWPOOL" {
		t.Errorf("expected sdc pool to be synced to NEWPOOL, got %+v", sdc)
	}

	// Test Spindown, Standby, Locate, and SMART Test using short device name (as sent by app.js)
	if err := m.SetSpindown("sdd", 300); err != nil {
		t.Fatalf("SetSpindown failed: %v", err)
	}
	if err := m.ForceStandby("sdd"); err != nil {
		t.Fatalf("ForceStandby failed: %v", err)
	}
	if _, err := m.ToggleLocate("sdd"); err != nil {
		t.Fatalf("ToggleLocate failed: %v", err)
	}
	if err := m.TriggerSmartTest("sdd", "short"); err != nil {
		t.Fatalf("TriggerSmartTest failed: %v", err)
	}

	disks, _ = m.ListDisks()
	for _, d := range disks {
		if d.Name == "sdd" {
			sdd = d
			break
		}
	}
	if sdd.SpindownTimeoutSeconds != 300 {
		t.Errorf("expected SpindownTimeoutSeconds=300, got %d", sdd.SpindownTimeoutSeconds)
	}
	if !sdd.LocateLed {
		t.Errorf("expected LocateLed=true on sdd")
	}

	// Test WipeDisk protections
	if nvme0 != nil {
		m.mu.Lock()
		if cachedNvme, ok := m.cachedDisks["nvme0n1"]; ok {
			cachedNvme.IsSystemDisk = true
		}
		m.mu.Unlock()
		if err := m.WipeDisk("nvme0n1", "quick"); err == nil {
			t.Errorf("expected WipeDisk on system disk nvme0n1 to be blocked")
		}
	}
	if err := m.WipeDisk("sda", "quick"); err == nil {
		t.Errorf("expected WipeDisk on pool member sda to be blocked")
	}
	if err := m.WipeDisk("sdd", "quick"); err != nil {
		t.Errorf("expected WipeDisk on unallocated disk sdd to succeed, got: %v", err)
	}
}

func TestDiskPowerSettings_NormalizationPersistenceAndHdIdle(t *testing.T) {
	// 1. APM validation & hdparm output parser
	for _, tc := range []struct {
		raw     string
		wantDsp string
		wantArg string
		wantErr bool
	}{
		{"Disabled", "Disabled", "255", false},
		{"255", "Disabled", "255", false},
		{"off", "Disabled", "255", false},
		{"1", "1", "1", false},
		{"64", "64", "64", false},
		{"128", "128", "128", false},
		{"254", "254", "254", false},
		{"0", "", "", true},
		{"256", "", "", true},
		{"bogus", "", "", true},
	} {
		dsp, arg, err := NormalizeAPMLevel(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("expected error for NormalizeAPMLevel(%q)", tc.raw)
			}
			continue
		}
		if err != nil || dsp != tc.wantDsp || arg != tc.wantArg {
			t.Errorf("NormalizeAPMLevel(%q) = (%q, %q, %v), want (%q, %q, nil)", tc.raw, dsp, arg, err, tc.wantDsp, tc.wantArg)
		}
	}

	if got := parseHdparmAPMOutput("\n/dev/sdc:\n APM_level\t= not supported\n"); got != "Disabled" {
		t.Errorf("expected not supported APM output to map to Disabled, got %q", got)
	}
	if got := parseHdparmAPMOutput("\n/dev/sdc:\n APM_level\t= 192\n"); got != "192" {
		t.Errorf("expected APM_level=192, got %q", got)
	}
	if got := parseHdparmAPMOutput("\n/dev/sdc:\n APM_level\t= off\n"); got != "Disabled" {
		t.Errorf("expected APM_level=off to map to Disabled, got %q", got)
	}

	// 2. Spindown + APM persistence across manager reload (fixing reset-to-128 & Always On drift)
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "disks.json")
	hdIdlePath := filepath.Join(tmpDir, "hd-idle")
	if err := os.WriteFile(hdIdlePath, []byte("START_HD_IDLE=true\nHD_IDLE_OPTS=\"-i 900\"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	m := NewManager(true, hdIdlePath)
	m.SetConfigPath(cfgPath)

	if err := m.SetAPM("sdc", "Disabled"); err != nil {
		t.Fatalf("SetAPM(Disabled) failed: %v", err)
	}
	if err := m.SetEPC("sdc", "Disabled"); err != nil {
		t.Fatalf("SetEPC(Disabled) failed: %v", err)
	}
	if err := m.SetEPC("sdb", "Enabled"); err != nil {
		t.Fatalf("SetEPC(Enabled) failed: %v", err)
	}
	if err := m.SetSpindown("sdc", 0); err != nil {
		t.Fatalf("SetSpindown(0) failed: %v", err)
	}
	if err := m.SetSpindown("sdb", 600); err != nil {
		t.Fatalf("SetSpindown(600) failed: %v", err)
	}
	if err := m.SetSpindown("sdd", -5); err == nil {
		t.Errorf("expected negative spindown to return error")
	}

	// Sync hd-idle directly (mockMode SetSpindown skips real systemctl restart)
	m.mu.Lock()
	m.syncHdIdleConfigLocked()
	m.mu.Unlock()
	hdData, err := os.ReadFile(hdIdlePath)
	if err != nil {
		t.Fatal(err)
	}
	hdStr := string(hdData)
	if !strings.Contains(hdStr, "-i 0 -c ata") || !strings.Contains(hdStr, "-a sdb -i 600") {
		t.Errorf("unexpected hd-idle config: %s", hdStr)
	}

	// Disks without /dev/disk/by-id/... symlink (e.g. VM/QEMU disks) must emit bare kernel name ("sde", not "/dev/sde")
	m.mu.Lock()
	m.cachedDisks["sde"] = &DiskInfo{
		Name:            "sde",
		Path:            "/dev/sde",
		ByIDPath:        "/dev/sde",
		IsRotational:    true,
		SpindownSeconds: 1200,
	}
	m.syncHdIdleConfigLocked()
	m.mu.Unlock()
	hdDataFallback, err := os.ReadFile(hdIdlePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hdDataFallback), "-a sde -i 1200") || strings.Contains(string(hdDataFallback), "-a /dev/sde") {
		t.Errorf("expected bare kernel device fallback '-a sde -i 1200' without '/dev/', got: %s", string(hdDataFallback))
	}

	// Reload in a brand new Manager (simulates nasd restart / scan)
	m2 := NewManager(true, hdIdlePath)
	m2.SetConfigPath(cfgPath)
	disks2, err := m2.ListDisks()
	if err != nil {
		t.Fatal(err)
	}
	var sdc2, sdb2 *DiskInfo
	for _, d := range disks2 {
		if d.Name == "sdc" {
			sdc2 = d
		} else if d.Name == "sdb" {
			sdb2 = d
		}
	}
	if sdc2 == nil || sdc2.AdvPowerManagement != "Disabled" || sdc2.SpindownSeconds != 0 || sdc2.SpindownTimeoutSeconds != 0 {
		t.Fatalf("expected sdc persisted settings (Disabled, 0s) after reload, got %+v", sdc2)
	}
	if sdc2.ExtendedPowerConditions != "Disabled" {
		t.Fatalf("expected sdc2 persisted EPC=Disabled after reload, got %q", sdc2.ExtendedPowerConditions)
	}
	if sdb2 == nil || sdb2.SpindownSeconds != 600 || sdb2.SpindownTimeoutSeconds != 600 {
		t.Fatalf("expected sdb persisted spindown=600 after reload, got %+v", sdb2)
	}
	if sdb2.ExtendedPowerConditions != "Enabled" {
		t.Fatalf("expected sdb2 persisted EPC=Enabled after reload, got %q", sdb2.ExtendedPowerConditions)
	}

	// 3. Legacy map[string]int disks.json backward compatibility
	legacyPath := filepath.Join(tmpDir, "legacy-disks.json")
	if err := os.WriteFile(legacyPath, []byte(`{"sdc": 300}`), 0644); err != nil {
		t.Fatal(err)
	}
	m3 := NewManager(true, "")
	m3.SetConfigPath(legacyPath)
	for _, d := range func() []*DiskInfo { l, _ := m3.ListDisks(); return l }() {
		if d.Name == "sdc" && d.SpindownSeconds != 300 {
			t.Fatalf("expected legacy spindown 300 for sdc, got %d", d.SpindownSeconds)
		}
	}
}

func TestDiskStandbyZeroIOPreservation(t *testing.T) {
	m := NewManager(true, "")
	if err := m.ForceStandby("sdc"); err != nil {
		t.Fatalf("ForceStandby failed: %v", err)
	}

	m.mu.RLock()
	sdc := m.cachedDisks["sdc"]
	m.mu.RUnlock()

	if sdc.State != StateStandby || sdc.PowerState != "STANDBY" || sdc.TemperatureC != -1 {
		t.Fatalf("expected sdc in standby, got: %+v", sdc)
	}

	// Simulate mock/readBlockDevStat matching lastIOStats
	sdc.LastIOStats = "100 200 400"
	// In mock mode pollDiskStatesOnce skips, but we can verify field synchronization
	syncDiskFields(sdc)
	if sdc.PowerState != "STANDBY" {
		t.Errorf("expected PowerState to stay STANDBY, got %s", sdc.PowerState)
	}
}

func TestBlockIOInFlightAndSmartctlStandbyParser(t *testing.T) {
	if hasBlockIOInFlight("100 0 800 50 20 0 160 10 0 40 60") {
		t.Errorf("expected in_flight=0 to return false")
	}
	if !hasBlockIOInFlight("100 0 800 50 20 0 160 10 2 40 60") {
		t.Errorf("expected in_flight=2 to return true")
	}

	// 1. Standby exit code 2
	if st, ok := parseSmartctlStandbyOutput([]byte("Device is in STANDBY mode, exit(2)\n"), 2, errors.New("exit status 2")); !ok || st != StateStandby {
		t.Errorf("expected StateStandby for exit 2 standby output, got (%v, %v)", st, ok)
	}
	// 2. Active drive with historical error log entry (bitmask exit code 64) must be recognized as ACTIVE without falling back to hdparm -C
	activeBitmaskOut := []byte("Device Model:     WDC WD120EFBX-68B0EN0\nSerial Number:    WD-12345\nPower mode is:    ACTIVE or IDLE\n")
	if st, ok := parseSmartctlStandbyOutput(activeBitmaskOut, 64, errors.New("exit status 64")); !ok || st != StateActive {
		t.Errorf("expected StateActive for bitmask 64 active output, got (%v, %v)", st, ok)
	}
	// 3. LSI HBA requiring -d sat (exit code 2 with open failure) must return ok=false so caller retries with -d sat
	hbaOpenErrOut := []byte("Smartctl open device: /dev/sdb failed: Unable to detect device type\nPlease specify device type with the -d option.\n")
	if _, ok := parseSmartctlStandbyOutput(hbaOpenErrOut, 2, errors.New("exit status 2")); ok {
		t.Errorf("expected ok=false when smartctl fails to detect device type on HBA")
	}
}

func TestDiskSpindown_PreservedAcrossRebootSdXSwap(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "disks.json")

	// Before reboot:
	// - sdb is the 12TB MEDIA disk (ata-TOSHIBA_MG08ACA12TE_20E0A099) -> configured with 1 Hour Spindown (3600s) + EPC
	// - sde is a 2TB DATA disk (ata-WDC_WD20EFAX-68B29N0_WD-WCC4M124) -> configured with 30 Min Spindown (1800s)
	// - sdc is an SSD (ata-Samsung_SSD_870_EVO_S621NJ0R100001) -> Always On (0s)
	m1 := NewManager(true, "")
	m1.SetConfigPath(tmpFile)
	m1.mu.Lock()
	m1.cachedDisks = map[string]*DiskInfo{
		"sdb": {
			Name:         "sdb",
			Path:         "/dev/sdb",
			ByIDPath:     "/dev/disk/by-id/ata-TOSHIBA_MG08ACA12TE_20E0A099",
			Serial:       "20E0A09931AB",
			IsRotational: true,
			State:        StateActive,
		},
		"sdc": {
			Name:         "sdc",
			Path:         "/dev/sdc",
			ByIDPath:     "/dev/disk/by-id/ata-Samsung_SSD_870_EVO_S621NJ0R100001",
			Serial:       "S621NJ0R100001",
			IsRotational: false,
			State:        StateActive,
		},
		"sde": {
			Name:         "sde",
			Path:         "/dev/sde",
			ByIDPath:     "/dev/disk/by-id/ata-WDC_WD20EFAX-68B29N0_WD-WCC4M124",
			Serial:       "WD-WCC4M124",
			IsRotational: true,
			State:        StateActive,
		},
	}
	m1.mu.Unlock()

	if err := m1.SetSpindown("/dev/disk/by-id/ata-TOSHIBA_MG08ACA12TE_20E0A099", 3600); err != nil {
		t.Fatalf("failed to set spindown for 12TB disk: %v", err)
	}
	if err := m1.SetEPC("/dev/disk/by-id/ata-TOSHIBA_MG08ACA12TE_20E0A099", "Enabled"); err != nil {
		t.Fatalf("failed to set EPC for 12TB disk: %v", err)
	}
	if err := m1.SetSpindown("/dev/disk/by-id/ata-WDC_WD20EFAX-68B29N0_WD-WCC4M124", 1800); err != nil {
		t.Fatalf("failed to set spindown for 2TB disk: %v", err)
	}

	// Simulate Reboot where kernel reassigns sdX device letters:
	// - sdb is now the Samsung SSD (which was unconfigured on sdc before reboot!)
	// - sde is now the 12TB Toshiba MEDIA disk (which was sdb before reboot!)
	// - sdc is now the 2TB WD DATA disk (which was sde before reboot!)
	m2 := NewManager(true, "")
	m2.SetConfigPath(tmpFile)
	m2.mu.Lock()
	// 1. Samsung SSD now lands on "sdb": must NOT inherit old sdb's 3600s spindown!
	if cfg, ok := m2.lookupSavedConfigLocked("sdb", "/dev/disk/by-id/ata-Samsung_SSD_870_EVO_S621NJ0R100001", "S621NJ0R100001"); ok {
		t.Errorf("unconfigured SSD landing on old sdb name must not inherit sdb's config, got: %+v", cfg)
	}

	// 2. 12TB Toshiba disk now lands on "sde": must keep its 3600s spindown and EPC="Enabled"!
	cfgToshiba, ok := m2.lookupSavedConfigLocked("sde", "/dev/disk/by-id/ata-TOSHIBA_MG08ACA12TE_20E0A099", "20E0A09931AB")
	if !ok {
		t.Fatalf("expected 12TB Toshiba disk config to be found by ByIDPath/Serial after sdX shift to sde")
	}
	if cfgToshiba.SpindownSeconds == nil || *cfgToshiba.SpindownSeconds != 3600 || cfgToshiba.ExtendedPowerConditions != "Enabled" {
		t.Errorf("expected 12TB Toshiba disk to retain Spindown=3600 and EPC=Enabled, got: %+v", cfgToshiba)
	}

	// 3. 2TB WD disk now lands on "sdc": must keep its 1800s spindown!
	cfgWD, ok := m2.lookupSavedConfigLocked("sdc", "/dev/disk/by-id/ata-WDC_WD20EFAX-68B29N0_WD-WCC4M124", "WD-WCC4M124")
	if !ok {
		t.Fatalf("expected 2TB WD disk config to be found by ByIDPath/Serial after sdX shift to sdc")
	}
	if cfgWD.SpindownSeconds == nil || *cfgWD.SpindownSeconds != 1800 {
		t.Errorf("expected 2TB WD disk to retain Spindown=1800, got: %+v", cfgWD)
	}
	m2.mu.Unlock()

	// Verify serial number extraction from /dev/disk/by-id/ fallback when sysfs serial is empty
	if got := extractSerialFromByID("/dev/disk/by-id/ata-WDC_WD120EFBX-68B0EN0_WD-WCC4M123456"); got != "WD-WCC4M123456" {
		t.Errorf("unexpected extracted serial: %q", got)
	}
	if got := extractSerialFromByID("/dev/disk/by-id/nvme-Samsung_SSD_980_PRO_2TB_S5GXNX0R123456_1"); got != "S5GXNX0R123456" {
		t.Errorf("expected NVMe namespace suffix _1 to be stripped, got %q", got)
	}
}

func TestSmartParsingAndPartitionStripping(t *testing.T) {
	// 1. Empty / standby smartctl output must return ok=false so existing warnings aren't wiped
	if _, _, _, _, _, _, _, ok := parseSmartAttributesOutput(nil); ok {
		t.Fatal("expected ok=false for empty smartctl output")
	}
	if _, _, _, _, _, _, _, ok := parseSmartAttributesOutput([]byte("Device is in STANDBY mode, exit(2)\n")); ok {
		t.Fatal("expected ok=false for standby smartctl output")
	}

	// 2. FAILED overall health MUST NOT be downgraded to WARNING when reallocated sectors > 0
	failedOut := []byte(`
Serial Number:    WD-FAIL999
SMART overall-health self-assessment test result: FAILED!
  5 Reallocated_Sector_Ct   0x0033   001   001   010    Pre-fail  Always   FAILING_NOW 142
194 Temperature_Celsius     0x0022   110   100   000    Old_age   Always       -       42
`)
	temp, _, realloc, _, status, _, serial, ok := parseSmartAttributesOutput(failedOut)
	if !ok {
		t.Fatal("expected ok=true for valid failed SMART output")
	}
	if status != "FAILED" {
		t.Fatalf("CRITICAL: SMART FAILED was downgraded to %q", status)
	}
	if realloc != 142 || temp != 42 || serial != "WD-FAIL999" {
		t.Fatalf("unexpected parsed SMART values: temp=%d realloc=%d serial=%q", temp, realloc, serial)
	}

	// 3. stripPartition must only strip NVMe p<digits> partitions, not arbitrary 'p' in model names
	if got := stripPartition("nvme0n1p1"); got != "nvme0n1" {
		t.Errorf("stripPartition(nvme0n1p1) = %q, want nvme0n1", got)
	}
	if got := stripPartition("nvme-Crucial_Plus_Corp"); got != "nvme-Crucial_Plus_Corp" {
		t.Errorf("stripPartition corrupted non-partition NVMe name: %q", got)
	}

	// 4. Generic permission denied error with exitCode=2 must NOT falsely report STANDBY
	if st, ok := parseSmartctlStandbyOutput([]byte("Smartctl: Permission denied\n"), 2, errors.New("exit status 2")); ok || st == StateStandby {
		t.Fatalf("expected ok=false for permission denied exit 2, got (%v, %v)", st, ok)
	}
}

