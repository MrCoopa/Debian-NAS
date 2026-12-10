package system

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystem_ServicesProbeAndStateMapping(t *testing.T) {
	services := buildServicesFromStates([]string{"active", "inactive", "failed", "activating", "unknown"})
	if len(services) != len(coreServiceCatalog) {
		t.Fatalf("expected %d services, got %d", len(coreServiceCatalog), len(services))
	}
	if !services[0].Active || services[0].BadgeClass != "green" {
		t.Fatalf("expected active service green, got %+v", services[0])
	}
	if services[1].Active || services[1].BadgeClass != "slate" || services[1].StateLabel != "Inactive (stopped)" {
		t.Fatalf("expected inactive service slate, got %+v", services[1])
	}
	if services[2].BadgeClass != "red" || services[2].StateLabel != "Failed" {
		t.Fatalf("expected failed service red, got %+v", services[2])
	}
	if services[3].BadgeClass != "amber" || services[3].StateLabel != "Activating" {
		t.Fatalf("expected activating service amber, got %+v", services[3])
	}
	if services[4].BadgeClass != "slate" {
		t.Fatalf("expected unknown service slate, got %+v", services[4])
	}

	status := NewCollector(true).GetStatus()
	if len(status.Services) != len(coreServiceCatalog) {
		t.Fatalf("expected %d services in mock SystemStatus, got %d", len(coreServiceCatalog), len(status.Services))
	}
}

func TestSystem_ParseArcSizeInputAndValidation(t *testing.T) {
	cases := []struct {
		raw     string
		unit    string
		want    uint64
		wantErr bool
	}{
		{"", "GiB", 0, false},
		{"0", "GiB", 0, false},
		{"auto", "GiB", 0, false},
		{"4", "GiB", 4 * 1024 * 1024 * 1024, false},
		{"2.5", "GiB", uint64(2.5 * 1024 * 1024 * 1024), false},
		{"512MiB", "GiB", 512 * 1024 * 1024, false},
		{"2,5G", "MiB", uint64(2.5 * 1024 * 1024 * 1024), false},
		{"-1", "GiB", 0, true},
		{"abc", "GiB", 0, true},
	}
	for _, tc := range cases {
		got, err := ParseArcSizeInput(tc.raw, tc.unit)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseArcSizeInput(%q, %q) err=%v wantErr=%v", tc.raw, tc.unit, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("ParseArcSizeInput(%q, %q) = %d, want %d", tc.raw, tc.unit, got, tc.want)
		}
	}

	c := NewCollector(true)
	// Below 64 MiB floor
	if _, err := c.SetArcConfig(16*1024*1024, 0); err == nil {
		t.Fatalf("expected error for max < 64 MiB")
	}
	// Above 90% RAM
	if _, err := c.SetArcConfig(15*1024*1024*1024+512*1024*1024, 0); err == nil {
		t.Fatalf("expected error for max > 90%% RAM")
	}
	// min > max
	if _, err := c.SetArcConfig(2*1024*1024*1024, 4*1024*1024*1024); err == nil {
		t.Fatalf("expected error when min > max")
	}

	// Valid mock update clamps active ARC & updates SystemStatus
	updated, err := c.SetArcConfig(4*1024*1024*1024, 512*1024*1024)
	if err != nil {
		t.Fatalf("valid SetArcConfig failed: %v", err)
	}
	if updated.MaxBytes != 4*1024*1024*1024 || updated.MinBytes != 512*1024*1024 || !updated.Persisted || updated.IsAutoMax {
		t.Fatalf("unexpected updated ARC config: %+v", updated)
	}
	if st := c.GetStatus(); st.Memory.ZfsArcBytes > 4*1024*1024*1024 || st.ZfsArc.MaxBytes != 4*1024*1024*1024 {
		t.Fatalf("GetStatus did not reflect new ARC limit: memArc=%d zfsArc=%+v", st.Memory.ZfsArcBytes, st.ZfsArc)
	}
}

func TestSystem_RealArcKernelAndModprobePersistence(t *testing.T) {
	dir := t.TempDir()
	paramsDir := filepath.Join(dir, "params")
	if err := os.MkdirAll(paramsDir, 0755); err != nil {
		t.Fatal(err)
	}
	maxParam := filepath.Join(paramsDir, "zfs_arc_max")
	minParam := filepath.Join(paramsDir, "zfs_arc_min")
	// Seed high min & max to ensure shrink path writes min before max safely.
	_ = os.WriteFile(maxParam, []byte("8589934592"), 0644)
	_ = os.WriteFile(minParam, []byte("4294967296"), 0644)

	statsPath := filepath.Join(dir, "arcstats")
	_ = os.WriteFile(statsPath, []byte("name type data\nsize 4 1073741824\nc 4 4294967296\nc_max 4 4294967296\nc_min 4 536870912\nhits 4 950\nmisses 4 50\n"), 0644)

	memPath := filepath.Join(dir, "meminfo")
	_ = os.WriteFile(memPath, []byte("MemTotal:        8388608 kB\nMemAvailable:    4194304 kB\n"), 0644)

	modPath := filepath.Join(dir, "modprobe.d", "zfs.conf")
	_ = os.MkdirAll(filepath.Dir(modPath), 0755)
	_ = os.WriteFile(modPath, []byte("# existing ZFS config\noptions zfs zfs_prefetch_disable=1 zfs_arc_max=8589934592\n"), 0644)

	c := &Collector{mockMode: false}
	c.SetArcPaths(statsPath, paramsDir, modPath, memPath)

	// Shrink max below previous kernel min (4 GiB -> 2 GiB max, 256 MiB min)
	cfg, err := c.SetArcConfig(2*1024*1024*1024, 256*1024*1024)
	if err != nil {
		t.Fatalf("SetArcConfig real path failed: %v", err)
	}
	if !cfg.Persisted || !cfg.KernelModuleLoaded || cfg.MaxInputValue != "2" || cfg.MaxInputUnit != "GiB" {
		t.Fatalf("unexpected real ARC config: %+v", cfg)
	}

	gotMax, _ := os.ReadFile(maxParam)
	gotMin, _ := os.ReadFile(minParam)
	if string(gotMax) != "2147483648" || string(gotMin) != "268435456" {
		t.Fatalf("kernel params mismatch: max=%s min=%s", gotMax, gotMin)
	}

	modRaw, _ := os.ReadFile(modPath)
	modStr := string(modRaw)
	if !strings.Contains(modStr, "# existing ZFS config") || !strings.Contains(modStr, "zfs_prefetch_disable=1") || !strings.Contains(modStr, "zfs_arc_max=2147483648") || !strings.Contains(modStr, "zfs_arc_min=268435456") {
		t.Fatalf("modprobe file did not preserve existing options or write new limits:\n%s", modStr)
	}

	// Simulate kernel reset before startup, then verify ApplyPersistedArcOnStartup restores from zfs.conf
	_ = os.WriteFile(maxParam, []byte("0"), 0644)
	_ = os.WriteFile(minParam, []byte("0"), 0644)
	if err := c.ApplyPersistedArcOnStartup(); err != nil {
		t.Fatalf("ApplyPersistedArcOnStartup failed: %v", err)
	}

	// Verify reset to Auto removes zfs_arc_* while keeping unrelated options
	if _, err := c.SetArcConfig(0, 0); err != nil {
		t.Fatalf("reset SetArcConfig(0,0) failed: %v", err)
	}
	modAfterReset, _ := os.ReadFile(modPath)
	if strings.Contains(string(modAfterReset), "zfs_arc_max") || !strings.Contains(string(modAfterReset), "zfs_prefetch_disable=1") {
		t.Fatalf("reset to Auto did not clean zfs_arc_* or dropped unrelated option:\n%s", modAfterReset)
	}
}

func TestTriggerPowerAction(t *testing.T) {
	c := &Collector{mockMode: true}
	var got []string
	c.powerExecFn = func(action string) error {
		got = append(got, action)
		return nil
	}
	if err := c.TriggerPowerAction("reboot"); err != nil {
		t.Fatalf("reboot failed: %v", err)
	}
	if err := c.TriggerPowerAction("poweroff"); err != nil {
		t.Fatalf("poweroff failed: %v", err)
	}
	if len(got) != 2 || got[0] != "reboot" || got[1] != "shutdown" {
		t.Fatalf("unexpected power actions: %v", got)
	}
	if err := c.TriggerPowerAction("hibernate"); err == nil {
		t.Fatalf("expected invalid action to be rejected")
	}

	// Mock mode without hook must not execute anything
	c2 := &Collector{mockMode: true}
	if err := c2.TriggerPowerAction("shutdown"); err != nil {
		t.Fatalf("mock shutdown failed: %v", err)
	}
}

func TestSystem_SafeUint64DiffAndWholeDiskstatsDevice(t *testing.T) {
	if got := safeUint64Diff(100, 40); got != 60 {
		t.Fatalf("safeUint64Diff(100, 40) = %d, want 60", got)
	}
	// Counter reset / wrap must return 0 instead of uint64 underflow
	if got := safeUint64Diff(10, 100); got != 0 {
		t.Fatalf("safeUint64Diff(10, 100) = %d, want 0", got)
	}

	whole := []string{"sda", "sdb", "sdaa", "vda", "xvda", "nvme0n1", "nvme1n2"}
	for _, dev := range whole {
		if !isWholeDiskstatsDevice(dev) {
			t.Errorf("expected %q to be treated as whole disk", dev)
		}
	}
	parts := []string{"sda1", "sdaa1", "vda2", "xvda1", "nvme0n1p1", "loop0", "dm-0", "sr0"}
	for _, dev := range parts {
		if isWholeDiskstatsDevice(dev) {
			t.Errorf("expected %q NOT to be treated as whole disk", dev)
		}
	}
}

func TestSystem_CloneSystemStatusDeepCopy(t *testing.T) {
	orig := &SystemStatus{
		Hostname: "nas",
		CPU:      CPUInfo{LoadAvg: []float64{0.1, 0.2, 0.3}},
		Network:  []NetworkInfo{{Name: "eth0", State: "UP"}},
		NetworkIO: NetworkIOInfo{
			RxHistory: []float64{1, 2, 3},
			TxHistory: []float64{4, 5, 6},
		},
		DiskIO: DiskIOInfo{
			History: []float64{10, 20},
			Devices: map[string]*DeviceIOInfo{
				"sda": {
					Device:       "sda",
					History:      []float64{1, 2},
					ReadHistory:  []float64{3, 4},
					WriteHistory: []float64{5, 6},
				},
			},
		},
		Services: []ServiceStatus{{Name: "SMB", Unit: "smbd.service", Active: true}},
	}

	cp := cloneSystemStatus(orig)
	cp.CPU.LoadAvg[0] = 99
	cp.Network[0].State = "DOWN"
	cp.NetworkIO.RxHistory[0] = 999
	cp.DiskIO.History[0] = 888
	cp.DiskIO.Devices["sda"].ReadHistory[0] = 777
	cp.DiskIO.Devices["sdb"] = &DeviceIOInfo{Device: "sdb"}
	cp.Services[0].Active = false

	if orig.CPU.LoadAvg[0] != 0.1 || orig.Network[0].State != "UP" || orig.NetworkIO.RxHistory[0] != 1 {
		t.Fatalf("cloneSystemStatus leaked slice mutation into original")
	}
	if orig.DiskIO.History[0] != 10 || orig.DiskIO.Devices["sda"].ReadHistory[0] != 3 || len(orig.DiskIO.Devices) != 1 {
		t.Fatalf("cloneSystemStatus leaked DiskIO map/slice mutation into original")
	}
	if !orig.Services[0].Active {
		t.Fatalf("cloneSystemStatus leaked Services slice mutation into original")
	}
}

func TestSystem_ArcValidationMinAboveAutoMaxAndInlineComments(t *testing.T) {
	c := NewCollector(true) // mockTotalRamBytes = 16 GiB => default auto max = 8 GiB
	if _, err := c.SetArcConfig(0, 9*1024*1024*1024); err == nil {
		t.Fatalf("expected error when max=0 (Auto) and min > 50%% RAM")
	}

	modPath := filepath.Join(t.TempDir(), "zfs.conf")
	content := "# Header comment\noptions zfs zfs_prefetch_disable=1 zfs_arc_max=2147483648 zfs_arc_min=536870912 # inline comment zfs_arc_max=999\n"
	if err := os.WriteFile(modPath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	gotMax, gotMin, found := readModprobeZfsArc(modPath)
	if !found || gotMax != 2147483648 || gotMin != 536870912 {
		t.Fatalf("readModprobeZfsArc failed with inline comment: max=%d min=%d found=%v", gotMax, gotMin, found)
	}

	if err := upsertModprobeZfsArc(modPath, 4294967296, 1073741824); err != nil {
		t.Fatalf("upsertModprobeZfsArc failed: %v", err)
	}
	gotMax, gotMin, found = readModprobeZfsArc(modPath)
	if !found || gotMax != 4294967296 || gotMin != 1073741824 {
		t.Fatalf("readModprobeZfsArc after upsert failed: max=%d min=%d found=%v", gotMax, gotMin, found)
	}
	raw, _ := os.ReadFile(modPath)
	if !strings.Contains(string(raw), "# Header comment") || !strings.Contains(string(raw), "zfs_prefetch_disable=1") || strings.Contains(string(raw), "zfs_arc_max=999") {
		t.Fatalf("upsertModprobeZfsArc did not preserve header/options or leaked commented token:\n%s", string(raw))
	}
}

func TestEnterprise_ServiceControlNetworkTLSAndBackup(t *testing.T) {
	// 1. Service control validation
	c := NewCollector(true)
	if err := c.ControlService("zfs.target", "stop"); err == nil {
		t.Fatal("expected stopping zfs.target to be rejected")
	}
	if err := c.ControlService("smbd.service", "rm -rf"); err == nil {
		t.Fatal("expected invalid service action to be rejected")
	}
	if err := c.ControlService("smbd.service", "restart"); err != nil {
		t.Fatalf("ControlService(smbd.service, restart) failed: %v", err)
	}
	unit, logs, err := c.GetServiceLogs("smbd.service", 50)
	if err != nil || unit != "smbd.service" || !strings.Contains(logs, "smbd") {
		t.Fatalf("GetServiceLogs failed: unit=%q err=%v logs=%s", unit, err, logs)
	}

	// 2. Network Interface Normalization & Debian interfaces(5) rendering
	bond, err := NormalizeNetworkInterfaceConfig(NetworkInterfaceConfig{
		Name:        "bond0",
		Type:        "bond",
		Mode:        "static",
		AddressCIDR: "192.168.2.199/24",
		Gateway:     "192.168.2.1",
		DNS:         "192.168.2.1, 1.1.1.1",
		MTU:         9000,
		BondMode:    "802.3ad",
		BondSlaves:  []string{"enp3s0", "enp4s0"},
	})
	if err != nil {
		t.Fatalf("NormalizeNetworkInterfaceConfig(bond) failed: %v", err)
	}
	vlan, err := NormalizeNetworkInterfaceConfig(NetworkInterfaceConfig{
		Type:        "vlan",
		Mode:        "static",
		VlanParent:  "bond0",
		VlanID:      20,
		AddressCIDR: "10.20.0.10/24",
	})
	if err != nil {
		t.Fatalf("NormalizeNetworkInterfaceConfig(vlan) failed: %v", err)
	}
	if vlan.Name != "bond0.20" {
		t.Fatalf("expected auto VLAN name bond0.20, got %q", vlan.Name)
	}
	rendered := renderDebianInterfacesConf([]NetworkInterfaceConfig{bond, vlan})
	for _, want := range []string{"auto bond0", "mtu 9000", "bond-slaves enp3s0 enp4s0", "bond-mode 802.3ad", "bond-lacp-rate fast", "auto bond0.20", "vlan-raw-device bond0"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("expected %q in rendered interfaces config:\n%s", want, rendered)
		}
	}

	// 3. Self-signed TLS Cert generation & inspection
	tlsDir := t.TempDir()
	certPath := filepath.Join(tlsDir, "cert.pem")
	keyPath := filepath.Join(tlsDir, "key.pem")
	if err := GenerateSelfSignedCert(certPath, keyPath, []string{"nas.home.arpa", "192.168.2.199"}); err != nil {
		t.Fatalf("GenerateSelfSignedCert failed: %v", err)
	}
	subj, _, exp, sans, selfSigned, exists := InspectTLSCert(certPath)
	if !exists || !selfSigned || subj == "" || exp == "" || len(sans) < 2 {
		t.Fatalf("InspectTLSCert returned invalid metadata: exists=%v ss=%v subj=%q exp=%q sans=%v", exists, selfSigned, subj, exp, sans)
	}
	if err := SaveCustomTLSCert([]byte("not-a-cert"), []byte("not-a-key"), certPath, keyPath); err == nil {
		t.Fatal("expected SaveCustomTLSCert to reject invalid PEM data")
	}

	// 4. Config Backup Archive export + safe restore + path traversal rejection
	archive, fname, err := CreateConfigBackupArchive(true)
	if err != nil || len(archive) == 0 || !strings.HasSuffix(fname, ".tar.gz") {
		t.Fatalf("CreateConfigBackupArchive failed: len=%d fname=%q err=%v", len(archive), fname, err)
	}
	restored, err := ValidateAndExtractConfigBackup(archive, true)
	if err != nil || len(restored) < 3 {
		t.Fatalf("ValidateAndExtractConfigBackup failed: restored=%v err=%v", restored, err)
	}

	// Craft malicious archive attempting to overwrite /etc/shadow
	var evilBuf bytes.Buffer
	gw := gzip.NewWriter(&evilBuf)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{Name: "etc/shadow", Mode: 0600, Size: 4})
	_, _ = tw.Write([]byte("evil"))
	_ = tw.Close()
	_ = gw.Close()
	if _, err := ValidateAndExtractConfigBackup(evilBuf.Bytes(), true); err == nil {
		t.Fatal("CRITICAL: ValidateAndExtractConfigBackup accepted disallowed /etc/shadow path")
	}
}

func TestBuildDiskIO_ChartAndSortedDevices(t *testing.T) {
	c := NewCollector(true)
	status := c.GetStatus()
	if status == nil {
		t.Fatal("GetStatus returned nil")
	}
	dio := status.DiskIO
	if dio.ReadRateHuman == "" || dio.WriteRateHuman == "" || dio.MaxScale == "" || dio.MidScale == "" {
		t.Fatalf("expected populated DiskIO human rates and scales, got %+v", dio)
	}
	if dio.ReadPoints == "" || dio.WritePoints == "" || dio.ReadAreaPoints == "" || dio.WriteAreaPoints == "" {
		t.Fatalf("expected populated DiskIO SVG polyline/polygon points, got %+v", dio)
	}
	if len(dio.DeviceList) < 2 {
		t.Fatalf("expected sorted DeviceList with >=2 mock devices, got %d", len(dio.DeviceList))
	}
	if dio.DeviceList[0].Device != "sda" || dio.DeviceList[1].Device != "sdb" {
		t.Fatalf("expected DeviceList sorted alphabetically [sda, sdb], got [%s, %s]", dio.DeviceList[0].Device, dio.DeviceList[1].Device)
	}
	if dio.DeviceList[0].ReadRateHuman == "" || dio.DeviceList[0].WriteRateHuman == "" {
		t.Fatalf("expected per-device human R/W rates, got %+v", dio.DeviceList[0])
	}
}





