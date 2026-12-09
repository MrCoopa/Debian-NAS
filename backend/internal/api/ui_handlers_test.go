package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"debian-nas/internal/cloudsync"
	"debian-nas/internal/config"
	"debian-nas/internal/disks"
	"debian-nas/internal/shares"
	"debian-nas/internal/system"
	"debian-nas/internal/web"
	"debian-nas/internal/zfs"
)

func createTestServer(t *testing.T) *Server {
	cfg := &config.Config{
		MockMode: true,
	}
	sys := system.NewCollector(true)
	dm := disks.NewManager(true, "")
	zm := zfs.NewManager(true)
	sm := shares.NewManager(true, "", "")
	cm := cloudsync.NewManager(true, "")
	staticSub, err := web.GetFS()
	if err != nil {
		t.Fatalf("web.GetFS error: %v", err)
	}

	return NewServer(cfg, sys, dm, zm, sm, cm, staticSub)
}

func TestUI_RootAndPartials(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Unauthenticated Root Layout redirects to /login
	unauthReq := httptest.NewRequest("GET", "/", nil)
	unauthRR := httptest.NewRecorder()
	handler.ServeHTTP(unauthRR, unauthReq)

	if unauthRR.Code != http.StatusSeeOther {
		t.Fatalf("Unauthenticated GET / returned status %d, expected 303 See Other", unauthRR.Code)
	}
	if loc := unauthRR.Header().Get("Location"); loc != "/login" {
		t.Fatalf("Expected redirect to /login, got: %s", loc)
	}

	// 2. Login Page
	loginReq := httptest.NewRequest("GET", "/login", nil)
	loginRR := httptest.NewRecorder()
	handler.ServeHTTP(loginRR, loginReq)

	if loginRR.Code != http.StatusOK {
		t.Fatalf("GET /login returned status %d, expected 200", loginRR.Code)
	}
	loginBody := loginRR.Body.String()
	if !strings.Contains(strings.ToLower(loginBody), "debian") || !strings.Contains(strings.ToLower(loginBody), "username") {
		t.Errorf("GET /login missing expected login markup: %s", loginBody[:min(len(loginBody), 500)])
	}

	// 3. Login Submit (POST /login)
	loginForm := url.Values{
		"username": {"root"},
		"password": {"openmediavault"},
	}
	submitReq := httptest.NewRequest("POST", "/login", strings.NewReader(loginForm.Encode()))
	submitReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	submitRR := httptest.NewRecorder()
	handler.ServeHTTP(submitRR, submitReq)

	if submitRR.Code != http.StatusSeeOther {
		t.Fatalf("POST /login returned status %d, expected 303", submitRR.Code)
	}
	authCookie := submitRR.Result().Cookies()
	var userCookie, sessionCookie *http.Cookie
	for _, c := range authCookie {
		if c.Name == "nas_user" {
			userCookie = c
		} else if c.Name == "nas_session" {
			sessionCookie = c
		}
	}
	if userCookie == nil || userCookie.Value != "root" {
		t.Fatalf("Expected nas_user cookie to be 'root', got: %v", userCookie)
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("Expected nas_session cookie to be set, got: %v", sessionCookie)
	}
	if userCookie.MaxAge != 3*3600 {
		t.Errorf("Expected nas_user cookie MaxAge to be 10800 (3h), got: %d", userCookie.MaxAge)
	}

	// 4. Forged nas_user cookie without valid server-side session must redirect to /login
	forgedReq := httptest.NewRequest("GET", "/", nil)
	forgedReq.AddCookie(&http.Cookie{Name: "nas_user", Value: "root"})
	forgedRR := httptest.NewRecorder()
	handler.ServeHTTP(forgedRR, forgedReq)
	if forgedRR.Code != http.StatusSeeOther || forgedRR.Header().Get("Location") != "/login" {
		t.Fatalf("Expected forged nas_user cookie to redirect to /login, got %d (%s)", forgedRR.Code, forgedRR.Header().Get("Location"))
	}

	// 5. Authenticated Root Layout (with valid server-side session)
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(userCookie)
	req.AddCookie(sessionCookie)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("GET / (authenticated) returned status %d, expected 200. Body: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Debian") || !strings.Contains(body, "/static/htmx.min.js") || !strings.Contains(body, "/static/alpine.min.js") || strings.Contains(body, `hx-ext="morph"`) {
		t.Errorf("GET / missing expected markup: %s", body[:min(len(body), 500)])
	}

	// 5. Partials (authenticated)
	partials := []string{
		"/ui/partials/system",
		"/ui/partials/topbar",
		"/ui/partials/pools",
		"/ui/partials/disks",
		"/ui/partials/datasets",
		"/ui/partials/shares",
		"/ui/partials/users",
		"/ui/partials/snapshots",
		"/ui/partials/network",
		"/ui/partials/services",
		"/ui/partials/reporting",
		"/ui/partials/cloudsync",
		"/ui/partials/modals/snap_datasets",
	}

	for _, p := range partials {
		pReq := httptest.NewRequest("GET", p, nil)
		pRR := httptest.NewRecorder()
		handler.ServeHTTP(pRR, pReq)

		if pRR.Code != http.StatusOK {
			t.Errorf("GET %s returned status %d, expected 200", p, pRR.Code)
		}
		if pRR.Body.Len() == 0 {
			t.Errorf("GET %s returned empty body", p)
		}
	}
}

func TestUI_Actions(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Create User
	form := url.Values{
		"username": {"testuser"},
		"password": {"secret123"},
	}
	req := httptest.NewRequest("POST", "/ui/actions/shares/users", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/shares/users failed with status %d", rr.Code)
	}
	hxTrigger := rr.Header().Get("HX-Trigger")
	if !strings.Contains(hxTrigger, "showToast") || !strings.Contains(hxTrigger, "testuser") {
		t.Errorf("Expected HX-Trigger header with toast, got: %s", hxTrigger)
	}

	// 2. Create SMB Share
	shareForm := url.Values{
		"name":            {"testshare"},
		"path":            {"/mnt/tank/testshare"},
		"comment":         {"Test Share"},
		"proto":           {"smb"},
		"access":          {"restricted"},
		"allowed_clients": {"*"},
		"users":           {"testuser"},
	}
	req2 := httptest.NewRequest("POST", "/ui/actions/shares/smb", strings.NewReader(shareForm.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr2 := httptest.NewRecorder()
	handler.ServeHTTP(rr2, req2)

	if rr2.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/shares/smb failed with status %d", rr2.Code)
	}
	hxTrigger2 := rr2.Header().Get("HX-Trigger")
	if !strings.Contains(hxTrigger2, "testshare") {
		t.Errorf("Expected HX-Trigger to contain testshare, got: %s", hxTrigger2)
	}

	// 3. Delete SMB Share
	delReq := httptest.NewRequest("DELETE", "/ui/actions/shares/smb?name=testshare", nil)
	delRR := httptest.NewRecorder()
	handler.ServeHTTP(delRR, delReq)

	if delRR.Code != http.StatusOK {
		t.Fatalf("DELETE /ui/actions/shares/smb failed with status %d", delRR.Code)
	}
	if !strings.Contains(delRR.Header().Get("HX-Trigger"), "removed") {
		t.Errorf("Expected delete confirmation toast, got: %s", delRR.Header().Get("HX-Trigger"))
	}

	// 4. Create Share via unified /ui/actions/shares/save (SMB)
	unifiedForm := url.Values{
		"name":        {"mail-archiver"},
		"path":        {"/mnt/SSD-MIRROR/mail-archiver"},
		"proto":       {"smb"},
		"access":      {"restricted"},
		"valid_users": {"testuser"},
	}
	req4 := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(unifiedForm.Encode()))
	req4.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr4 := httptest.NewRecorder()
	handler.ServeHTTP(rr4, req4)

	if rr4.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/shares/save failed with status %d: %s", rr4.Code, rr4.Body.String())
	}
	if !strings.Contains(rr4.Header().Get("HX-Trigger"), "mail-archiver") {
		t.Errorf("Expected HX-Trigger to contain mail-archiver, got: %s", rr4.Header().Get("HX-Trigger"))
	}

	// 5. Create Share via unified /ui/actions/shares/save (NFS)
	nfsForm := url.Values{
		"path":            {"/mnt/SSD-MIRROR/nfs-export"},
		"proto":           {"nfs"},
		"access":          {"restricted"},
		"allowed_clients": {"192.168.1.0/24"},
	}
	req5 := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(nfsForm.Encode()))
	req5.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr5 := httptest.NewRecorder()
	handler.ServeHTTP(rr5, req5)

	if rr5.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/shares/save (NFS) failed with status %d: %s", rr5.Code, rr5.Body.String())
	}
	if !strings.Contains(rr5.Header().Get("HX-Trigger"), "nfs-export") {
		t.Errorf("Expected HX-Trigger to contain nfs-export, got: %s", rr5.Header().Get("HX-Trigger"))
	}

	// 6. Delete NFS Export via /ui/actions/shares/nfs
	delNfsReq := httptest.NewRequest("DELETE", "/ui/actions/shares/nfs?path=/mnt/SSD-MIRROR/nfs-export", nil)
	delNfsRR := httptest.NewRecorder()
	handler.ServeHTTP(delNfsRR, delNfsReq)

	if delNfsRR.Code != http.StatusOK {
		t.Fatalf("DELETE /ui/actions/shares/nfs failed with status %d", delNfsRR.Code)
	}
	if !strings.Contains(delNfsRR.Header().Get("HX-Trigger"), "removed") {
		t.Errorf("Expected delete confirmation toast, got: %s", delNfsRR.Header().Get("HX-Trigger"))
	}

	// 7. Disk actions endpoint check
	diskForm := url.Values{
		"pool":   {"DATA"},
		"device": {"sdb"},
	}
	diskReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/disk/offline", strings.NewReader(diskForm.Encode()))
	diskReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	diskRR := httptest.NewRecorder()
	handler.ServeHTTP(diskRR, diskReq)

	if diskRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/zfs/pools/disk/offline failed with status %d", diskRR.Code)
	}

	// 8. Cloud Sync: Toggle Job
	toggleReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/toggle?id=job-1", nil)
	toggleRR := httptest.NewRecorder()
	handler.ServeHTTP(toggleRR, toggleReq)
	if toggleRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/toggle failed with status %d", toggleRR.Code)
	}
	if !strings.Contains(toggleRR.Header().Get("HX-Trigger"), "cloudSyncUpdate") {
		t.Errorf("Expected cloudSyncUpdate trigger, got: %s", toggleRR.Header().Get("HX-Trigger"))
	}

	// 9. Cloud Sync: Run Job
	runReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/run?id=job-1", nil)
	runRR := httptest.NewRecorder()
	handler.ServeHTTP(runRR, runReq)
	if runRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/run failed with status %d", runRR.Code)
	}

	// 10. Cloud Sync: Save Job
	saveCsForm := url.Values{
		"description":   {"Daily Backup to B2"},
		"source_path":   {"/mnt/DATA"},
		"remote_target": {"b2_backup:nas-backups/DATA"},
		"direction":     {"PUSH"},
		"schedule":      {"0 2 00 * *"},
		"enabled":       {"true"},
	}
	saveCsReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/save", strings.NewReader(saveCsForm.Encode()))
	saveCsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveCsRR := httptest.NewRecorder()
	handler.ServeHTTP(saveCsRR, saveCsReq)
	if saveCsRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/save failed with status %d", saveCsRR.Code)
	}

	// 11. Cloud Sync: Delete Job
	delCsReq := httptest.NewRequest("DELETE", "/ui/actions/cloudsync/delete?id=job-2", nil)
	delCsRR := httptest.NewRecorder()
	handler.ServeHTTP(delCsRR, delCsReq)
	if delCsRR.Code != http.StatusOK {
		t.Fatalf("DELETE /ui/actions/cloudsync/delete failed with status %d", delCsRR.Code)
	}

	// 12. Snapshot UI Lifecycle (Create -> Clone -> Rollback -> Destroy)
	snapForm := url.Values{
		"dataset":       {"DATA/Fileshare"},
		"snapshot_name": {"ui-snap1"},
		"recursive":     {"true"},
	}
	snapReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots", strings.NewReader(snapForm.Encode()))
	snapReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	snapRR := httptest.NewRecorder()
	handler.ServeHTTP(snapRR, snapReq)
	if snapRR.Code != http.StatusOK || !strings.Contains(snapRR.Body.String(), "DATA/Fileshare@ui-snap1") {
		t.Fatalf("Snapshot creation UI failed (status %d): %s", snapRR.Code, snapRR.Header().Get("HX-Trigger"))
	}

	cloneForm := url.Values{
		"snapshot":       {"DATA/Fileshare@ui-snap1"},
		"target_dataset": {"DATA/Fileshare-ui-clone"},
	}
	cloneReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/clone", strings.NewReader(cloneForm.Encode()))
	cloneReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cloneRR := httptest.NewRecorder()
	handler.ServeHTTP(cloneRR, cloneReq)
	if cloneRR.Code != http.StatusOK || !strings.Contains(cloneRR.Header().Get("HX-Trigger"), "DATA/Fileshare-ui-clone") {
		t.Fatalf("Snapshot clone UI failed (status %d): %s", cloneRR.Code, cloneRR.Header().Get("HX-Trigger"))
	}

	rbForm := url.Values{"snapshot": {"DATA/Fileshare@ui-snap1"}}
	rbReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/rollback", strings.NewReader(rbForm.Encode()))
	rbReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rbRR := httptest.NewRecorder()
	handler.ServeHTTP(rbRR, rbReq)
	if rbRR.Code != http.StatusOK || !strings.Contains(rbRR.Header().Get("HX-Trigger"), "rolled back") {
		t.Fatalf("Snapshot rollback UI failed: %s", rbRR.Header().Get("HX-Trigger"))
	}

	delSnapReq := httptest.NewRequest("DELETE", "/ui/actions/zfs/snapshots?name="+url.QueryEscape("DATA/Fileshare/Milena@ui-snap1"), nil)
	delSnapRR := httptest.NewRecorder()
	handler.ServeHTTP(delSnapRR, delSnapReq)
	if delSnapRR.Code != http.StatusOK || !strings.Contains(delSnapRR.Header().Get("HX-Trigger"), "destroyed") {
		t.Fatalf("Snapshot destroy UI failed: %s", delSnapRR.Header().Get("HX-Trigger"))
	}
}

func TestUI_PoolLifecycleFreesDisksAndAllowsReCreateAndWipe(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	allDisks, err := srv.disks.ListDisks()
	if err != nil {
		t.Fatalf("ListDisks failed: %v", err)
	}
	var freePaths []string
	var freeNames []string
	var freeDevPaths []string
	for _, d := range allDisks {
		if !d.IsSystemDisk && d.ZfsPool == "" {
			p := d.ByIDPath
			if p == "" {
				p = d.Path
			}
			freePaths = append(freePaths, p)
			freeNames = append(freeNames, d.Name)
			freeDevPaths = append(freeDevPaths, d.Path)
		}
	}
	if len(freePaths) < 1 {
		t.Fatalf("expected at least 1 free mock disk, got %d", len(freePaths))
	}
	d1Path := freePaths[0]
	d1Name := freeNames[0]
	d1Dev := freeDevPaths[0]

	// 1. Create a test pool via UI
	createForm := url.Values{
		"name":        {"Test"},
		"vdev_type":   {"stripe"},
		"disks":       {d1Path},
		"ashift":      {"12"},
		"compression": {"zstd"},
	}
	createReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/create", strings.NewReader(createForm.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createRR := httptest.NewRecorder()
	handler.ServeHTTP(createRR, createReq)
	if createRR.Code != http.StatusOK || !strings.Contains(createRR.Body.String(), "Test") {
		t.Fatalf("pool create failed (status %d): %s", createRR.Code, createRR.Header().Get("HX-Trigger"))
	}

	// 2. Confirm modal disk checkboxes show assigned to Pool: Test
	modalReq := httptest.NewRequest("GET", "/ui/partials/modals/pool_disks", nil)
	modalRR := httptest.NewRecorder()
	handler.ServeHTTP(modalRR, modalReq)
	if modalRR.Code != http.StatusOK || !strings.Contains(modalRR.Body.String(), "Pool: Test") {
		t.Fatalf("expected Pool: Test in modal checkboxes, got: %s", modalRR.Body.String())
	}

	// 3. Wipe while assigned must fail
	wipeBusyForm := url.Values{"path": {d1Dev}, "confirm_wipe": {"true"}}
	wipeBusyReq := httptest.NewRequest("POST", "/ui/actions/disks/wipe", strings.NewReader(wipeBusyForm.Encode()))
	wipeBusyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wipeBusyRR := httptest.NewRecorder()
	handler.ServeHTTP(wipeBusyRR, wipeBusyReq)
	if !strings.Contains(wipeBusyRR.Header().Get("HX-Trigger"), "cannot wipe disk") {
		t.Fatalf("expected wipe block while assigned to pool, got: %s", wipeBusyRR.Header().Get("HX-Trigger"))
	}

	// 4. Destroy pool -> disks must immediately become Available again
	destroyForm := url.Values{
		"type": {"pool"},
		"name": {"Test"},
	}
	destroyReq := httptest.NewRequest("POST", "/ui/actions/zfs/destroy", strings.NewReader(destroyForm.Encode()))
	destroyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	destroyRR := httptest.NewRecorder()
	handler.ServeHTTP(destroyRR, destroyReq)
	if destroyRR.Code != http.StatusOK || !strings.Contains(destroyRR.Header().Get("HX-Trigger"), "diskUpdate") {
		t.Fatalf("pool destroy failed: %s", destroyRR.Header().Get("HX-Trigger"))
	}

	modalAfterDestroyReq := httptest.NewRequest("GET", "/ui/partials/modals/pool_disks", nil)
	modalAfterDestroyRR := httptest.NewRecorder()
	handler.ServeHTTP(modalAfterDestroyRR, modalAfterDestroyReq)
	bodyAfterDestroy := modalAfterDestroyRR.Body.String()
	if strings.Contains(bodyAfterDestroy, "Pool: Test") {
		t.Fatalf("disks still assigned to deleted pool 'Test': %s", bodyAfterDestroy)
	}
	if !strings.Contains(bodyAfterDestroy, d1Name) {
		t.Fatalf("expected freed disk %s in modal body", d1Name)
	}

	disksAfterDestroyReq := httptest.NewRequest("GET", "/ui/partials/disks", nil)
	disksAfterDestroyRR := httptest.NewRecorder()
	handler.ServeHTTP(disksAfterDestroyRR, disksAfterDestroyReq)
	if strings.Contains(disksAfterDestroyRR.Body.String(), "assigned (Test)") {
		t.Fatalf("disks table still shows stale 'assigned (Test)' after destroy")
	}

	// 5. Re-create pool on freed disks, then export -> verify freed + wipeable
	createForm.Set("name", "abc")
	recreateReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/create", strings.NewReader(createForm.Encode()))
	recreateReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recreateRR := httptest.NewRecorder()
	handler.ServeHTTP(recreateRR, recreateReq)
	if recreateRR.Code != http.StatusOK || !strings.Contains(recreateRR.Body.String(), "abc") {
		t.Fatalf("re-creating pool 'abc' on freed disks failed: %s", recreateRR.Header().Get("HX-Trigger"))
	}

	// Simulate external ZFS export/destroy bypassing disks manager to verify resync on read & wipe
	if err := srv.zfs.ExportPool("abc"); err != nil {
		t.Fatalf("direct ExportPool failed: %v", err)
	}

	modalAfterExportReq := httptest.NewRequest("GET", "/ui/partials/modals/pool_disks", nil)
	modalAfterExportRR := httptest.NewRecorder()
	handler.ServeHTTP(modalAfterExportRR, modalAfterExportReq)
	if strings.Contains(modalAfterExportRR.Body.String(), "Pool: abc") {
		t.Fatalf("modal checkboxes still show exported pool 'abc'")
	}

	// Re-create via ZFS directly so cache in disks is stale before wipe
	if err := srv.zfs.CreatePool("abc", "stripe", []string{d1Path}, 12, "zstd"); err != nil {
		t.Fatalf("direct CreatePool failed: %v", err)
	}
	// Sync disks into busy state first, then destroy outside disks manager
	poolMap, roleMap := srv.zfs.GetDiskPoolMap()
	srv.disks.SyncPoolMembership(poolMap, roleMap)
	if err := srv.zfs.DestroyPool("abc"); err != nil {
		t.Fatalf("direct DestroyPool failed: %v", err)
	}

	// Wipe must now sync membership first and succeed!
	wipeFreeForm := url.Values{"path": {d1Dev}, "confirm_wipe": {"true"}}
	wipeFreeReq := httptest.NewRequest("POST", "/ui/actions/disks/wipe", strings.NewReader(wipeFreeForm.Encode()))
	wipeFreeReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wipeFreeRR := httptest.NewRecorder()
	handler.ServeHTTP(wipeFreeRR, wipeFreeReq)
	if !strings.Contains(wipeFreeRR.Header().Get("HX-Trigger"), "wiped and initialized successfully") {
		t.Fatalf("expected wipe to succeed after pool destruction, got: %s", wipeFreeRR.Header().Get("HX-Trigger"))
	}
}

func TestUI_StandbySafeSmartBadgeIsGreen(t *testing.T) {
	srv := createTestServer(t)
	var buf strings.Builder
	data := &ViewData{
		Disks: []*disks.DiskInfo{
			{
				Name:          "sdc",
				Path:          "/dev/sdc",
				ByIDPath:      "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-scsi2",
				Model:         "QEMU QEMU HARDDISK",
				SizeBytes:     5 * 1024 * 1024 * 1024,
				State:         disks.StateStandby,
				SmartStatus:   "PASSED (Standby Safe)",
				SmartLastTest: "",
				VdevType:      "unassigned (Ready for Pool)",
			},
		},
	}
	if err := srv.web.Render(&buf, "partials/disks_table.html", data); err != nil {
		t.Fatalf("Render disks_table.html failed: %v", err)
	}
	rendered := buf.String()
	if !strings.Contains(rendered, `badge-status green`) || strings.Contains(rendered, `<span class="badge-status red">`) {
		t.Fatalf("expected PASSED (Standby Safe) badge to be green, got HTML: %s", rendered)
	}
}

func TestUI_DatasetRowActionsAndDestroyLifecycle(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Create a child dataset under DATA
	createDSForm := url.Values{
		"parent":      {"DATA"},
		"name":        {"Any12"},
		"compression": {"lz4"},
		"recordsize":  {"128K"},
	}
	createReq := httptest.NewRequest("POST", "/ui/actions/zfs/datasets", strings.NewReader(createDSForm.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createRR := httptest.NewRecorder()
	handler.ServeHTTP(createRR, createReq)
	if createRR.Code != http.StatusOK || !strings.Contains(createRR.Body.String(), "Any12") {
		t.Fatalf("dataset create failed: %s", createRR.Header().Get("HX-Trigger"))
	}

	// 2. Datasets partial must render an always-visible Actions column containing Destroy for DATA/Any12
	dsReq := httptest.NewRequest("GET", "/ui/partials/datasets", nil)
	dsRR := httptest.NewRecorder()
	handler.ServeHTTP(dsRR, dsReq)
	dsBody := dsRR.Body.String()
	if !strings.Contains(dsBody, `>Actions</th>`) {
		t.Fatalf("expected explicit Actions column in datasets table")
	}
	if strings.Contains(dsBody, "display: none;\n      gap: 0.35rem;") {
		t.Fatalf("expected row actions to be always visible rather than hover-hidden")
	}
	if !strings.Contains(dsBody, `data-dataset="DATA/Any12"`) || !strings.Contains(dsBody, `openDangerConfirm('dataset', $el.dataset.dataset)`) {
		t.Fatalf("expected Destroy action for child dataset DATA/Any12, got: %s", dsBody)
	}
	if !strings.Contains(dsBody, `data-dataset="DATA"`) || !strings.Contains(dsBody, `openCreateDataset($el.dataset.dataset)`) {
		t.Fatalf("expected + Dataset action using dataset attribute for DATA")
	}

	// 3. Destroy dataset via danger confirm endpoint
	destroyForm := url.Values{
		"type":          {"dataset"},
		"name":          {"DATA/Any12"},
		"delete_shares": {"true"},
	}
	destroyReq := httptest.NewRequest("POST", "/ui/actions/zfs/destroy", strings.NewReader(destroyForm.Encode()))
	destroyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	destroyRR := httptest.NewRecorder()
	handler.ServeHTTP(destroyRR, destroyReq)
	if destroyRR.Code != http.StatusOK {
		t.Fatalf("destroy dataset returned status %d", destroyRR.Code)
	}
	hxTrig := destroyRR.Header().Get("HX-Trigger")
	if !strings.Contains(hxTrig, "Dataset 'DATA/Any12' destroyed") || !strings.Contains(hxTrig, "datasetUpdate") {
		t.Fatalf("expected dataset destroy success + datasetUpdate trigger, got: %s", hxTrig)
	}

	// 4. Datasets partial after destroy must no longer include DATA/Any12
	afterReq := httptest.NewRequest("GET", "/ui/partials/datasets", nil)
	afterRR := httptest.NewRecorder()
	handler.ServeHTTP(afterRR, afterReq)
	if strings.Contains(afterRR.Body.String(), "DATA/Any12") {
		t.Fatalf("destroyed dataset DATA/Any12 still present in datasets partial")
	}
}

func TestUI_DestroyPoolWithChildDatasetsAndShares(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	allDisks, err := srv.disks.ListDisks()
	if err != nil {
		t.Fatalf("disks.ListDisks failed: %v", err)
	}
	var freeDiskPath string
	for _, d := range allDisks {
		if !d.IsSystemDisk && d.ZfsPool == "" {
			if d.ByIDPath != "" {
				freeDiskPath = d.ByIDPath
			} else {
				freeDiskPath = d.Path
			}
			break
		}
	}
	if freeDiskPath == "" {
		t.Fatalf("expected at least 1 free mock disk")
	}

	// 1. Create pool "Any" and child dataset "Any/Any12"
	createForm := url.Values{
		"name":        {"Any"},
		"vdev_type":   {"stripe"},
		"disks":       {freeDiskPath},
		"ashift":      {"12"},
		"compression": {"zstd"},
	}
	createReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/create", strings.NewReader(createForm.Encode()))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createRR := httptest.NewRecorder()
	handler.ServeHTTP(createRR, createReq)
	if createRR.Code != http.StatusOK || !strings.Contains(createRR.Body.String(), "Any") {
		t.Fatalf("pool 'Any' create failed: %s", createRR.Header().Get("HX-Trigger"))
	}

	dsForm := url.Values{
		"parent":      {"Any"},
		"name":        {"Any12"},
		"compression": {"lz4"},
		"recordsize":  {"128K"},
	}
	dsReq := httptest.NewRequest("POST", "/ui/actions/zfs/datasets", strings.NewReader(dsForm.Encode()))
	dsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dsRR := httptest.NewRecorder()
	handler.ServeHTTP(dsRR, dsReq)
	if dsRR.Code != http.StatusOK || !strings.Contains(dsRR.Body.String(), "Any12") {
		t.Fatalf("dataset 'Any/Any12' create failed: %s", dsRR.Header().Get("HX-Trigger"))
	}

	// 2. Attach SMB share on child dataset path and NFS export on pool path
	if err := srv.shares.SaveSmb(&shares.SmbShare{
		Name:    "any12share",
		Path:    "/mnt/Any/Any12",
		Enabled: true,
	}); err != nil {
		t.Fatalf("SaveSmb failed: %v", err)
	}
	if err := srv.shares.SaveNfs(&shares.NfsExport{
		Path:           "/mnt/Any",
		AllowedClients: "192.168.2.0/24",
		Options:        "rw,sync,no_subtree_check",
		Enabled:        true,
	}); err != nil {
		t.Fatalf("SaveNfs failed: %v", err)
	}

	// 3. Destroy pool "Any" with delete_shares=true
	destroyForm := url.Values{
		"type":          {"pool"},
		"name":          {"Any"},
		"delete_shares": {"true"},
	}
	destroyReq := httptest.NewRequest("POST", "/ui/actions/zfs/destroy", strings.NewReader(destroyForm.Encode()))
	destroyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	destroyRR := httptest.NewRecorder()
	handler.ServeHTTP(destroyRR, destroyReq)
	if destroyRR.Code != http.StatusOK {
		t.Fatalf("destroy pool returned status %d", destroyRR.Code)
	}
	trig := destroyRR.Header().Get("HX-Trigger")
	for _, expected := range []string{
		"ZFS pool 'Any' permanently destroyed",
		"poolUpdate",
		"datasetUpdate",
		"snapshotUpdate",
		"shareUpdate",
		"diskUpdate",
	} {
		if !strings.Contains(trig, expected) {
			t.Fatalf("expected HX-Trigger to contain %q, got: %s", expected, trig)
		}
	}

	// 4. Verify pool, child dataset, SMB share, and NFS export are all removed
	pools, _ := srv.zfs.ListPools()
	for _, p := range pools {
		if p.Name == "Any" {
			t.Fatalf("pool 'Any' still present after destroy")
		}
	}
	datasets, _ := srv.zfs.ListDatasets()
	for _, ds := range datasets {
		if ds.Name == "Any" || strings.HasPrefix(ds.Name, "Any/") {
			t.Fatalf("dataset %q still present after pool destroy", ds.Name)
		}
	}
	smbList, _ := srv.shares.ListSmb()
	for _, smb := range smbList {
		if smb.Name == "any12share" {
			t.Fatalf("SMB share 'any12share' still present after pool destroy")
		}
	}
	nfsList, _ := srv.shares.ListNfs()
	for _, nfs := range nfsList {
		if nfs.Path == "/mnt/Any" {
			t.Fatalf("NFS export '/mnt/Any' still present after pool destroy")
		}
	}

	// 5. Verify destroying an invalid/failing pool triggers an error toast rather than false success
	//    and that danger_confirm modal keeps errors visible inline via handleDangerDestroyResult.
	errForm := url.Values{
		"type": {"pool"},
		"name": {"bad pool!"},
	}
	errReq := httptest.NewRequest("POST", "/ui/actions/zfs/destroy", strings.NewReader(errForm.Encode()))
	errReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	errRR := httptest.NewRecorder()
	handler.ServeHTTP(errRR, errReq)
	errTrig := errRR.Header().Get("HX-Trigger")
	if !strings.Contains(errTrig, `"type":"error"`) || !strings.Contains(errTrig, "Error destroying pool") {
		t.Fatalf("expected error trigger for failing pool destroy, got: %s", errTrig)
	}

	var modalBuf strings.Builder
	if err := srv.web.Render(&modalBuf, "modals/danger_confirm.html", &ViewData{}); err != nil {
		t.Fatalf("Render danger_confirm.html failed: %v", err)
	}
	modalHTML := modalBuf.String()
	if !strings.Contains(modalHTML, "handleDangerDestroyResult($event)") || !strings.Contains(modalHTML, "dangerConfirm.error") {
		t.Fatalf("danger_confirm modal must wire handleDangerDestroyResult($event) and inline dangerConfirm.error")
	}
}

func TestUI_FreshShareCreateImmediatelyEditableAndModalsLiveRefresh(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. All live modal partial endpoints must return 200 OK with no-store Cache-Control.
	liveModalPartials := []string{
		"/ui/partials/modals/share_datasets",
		"/ui/partials/modals/parent_datasets",
		"/ui/partials/modals/available_disks",
		"/ui/partials/modals/importable_pools",
		"/ui/partials/modals/cloudsync_sources",
		"/ui/partials/shares",
	}
	for _, ep := range liveModalPartials {
		req := httptest.NewRequest("GET", ep, nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s returned status %d, expected 200", ep, rr.Code)
		}
		if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("GET %s missing no-store Cache-Control header, got: %q", ep, cc)
		}
	}

	// 2. Create a new pool and dataset without reloading the root page.
	poolForm := url.Values{
		"name":        {"livepool"},
		"vdev_type":   {"stripe"},
		"disks":       {"/dev/sdb"},
		"compression": {"lz4"},
	}
	poolReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/create", strings.NewReader(poolForm.Encode()))
	poolReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	poolRR := httptest.NewRecorder()
	handler.ServeHTTP(poolRR, poolReq)
	if poolRR.Code != http.StatusOK || !strings.Contains(poolRR.Header().Get("HX-Trigger"), "poolUpdate") {
		t.Fatalf("failed creating livepool: %d %s", poolRR.Code, poolRR.Header().Get("HX-Trigger"))
	}

	dsForm := url.Values{
		"parent":      {"livepool"},
		"name":        {"livefs"},
		"compression": {"lz4"},
		"recordsize":  {"128K"},
	}
	dsReq := httptest.NewRequest("POST", "/ui/actions/zfs/datasets", strings.NewReader(dsForm.Encode()))
	dsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	dsRR := httptest.NewRecorder()
	handler.ServeHTTP(dsRR, dsReq)
	if dsRR.Code != http.StatusOK || !strings.Contains(dsRR.Header().Get("HX-Trigger"), "datasetUpdate") {
		t.Fatalf("failed creating livepool/livefs: %d %s", dsRR.Code, dsRR.Header().Get("HX-Trigger"))
	}

	// Verify live modal endpoints immediately include the new dataset without a page reload.
	for _, ep := range []string{
		"/ui/partials/modals/share_datasets",
		"/ui/partials/modals/parent_datasets",
		"/ui/partials/modals/cloudsync_sources",
	} {
		req := httptest.NewRequest("GET", ep, nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if !strings.Contains(rr.Body.String(), "livepool/livefs") {
			t.Fatalf("expected %s to immediately expose new dataset livepool/livefs, got: %s", ep, rr.Body.String())
		}
	}

	// 3. Create an SMB share on the newly created dataset and verify returned markup is directly editable.
	smbForm := url.Values{
		"name":   {"live-smb"},
		"path":   {"/mnt/livepool/livefs"},
		"proto":  {"smb"},
		"access": {"restricted"},
	}
	smbReq := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(smbForm.Encode()))
	smbReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	smbRR := httptest.NewRecorder()
	handler.ServeHTTP(smbRR, smbReq)
	smbBody := smbRR.Body.String()
	for _, expect := range []string{
		`data-name="live-smb"`,
		`data-path="/mnt/livepool/livefs"`,
		`openEditSmbShare($el.dataset.name`,
		`hx-swap="outerHTML"`,
	} {
		if !strings.Contains(smbBody, expect) {
			t.Fatalf("saved SMB share partial missing %q so Edit without reload would fail", expect)
		}
	}

	// Edit that SMB share right away without reloading and verify Read-Only updates immediately in returned HTML.
	smbEditForm := url.Values{
		"orig_name": {"live-smb"},
		"orig_path": {"/mnt/livepool/livefs"},
		"name":      {"live-smb"},
		"path":      {"/mnt/livepool/livefs"},
		"proto":     {"smb"},
		"access":    {"readonly"},
	}
	smbEditReq := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(smbEditForm.Encode()))
	smbEditReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	smbEditRR := httptest.NewRecorder()
	handler.ServeHTTP(smbEditRR, smbEditReq)
	if !strings.Contains(smbEditRR.Body.String(), `data-readonly="true"`) {
		t.Fatalf("expected immediately updated SMB share to reflect data-readonly=\"true\", got: %s", smbEditRR.Body.String())
	}

	// 4. Create an NFS export and verify immediate editability without reload.
	nfsForm := url.Values{
		"name":            {"/mnt/livepool/livefs"},
		"path":            {"/mnt/livepool/livefs"},
		"proto":           {"nfs"},
		"access":          {"restricted"},
		"allowed_clients": {"192.168.10.0/24"},
	}
	nfsReq := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(nfsForm.Encode()))
	nfsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	nfsRR := httptest.NewRecorder()
	handler.ServeHTTP(nfsRR, nfsReq)
	nfsBody := nfsRR.Body.String()
	if !strings.Contains(nfsBody, `data-clients="192.168.10.0/24"`) || !strings.Contains(nfsBody, `openEditNfsShare($el.dataset.path`) {
		t.Fatalf("saved NFS export missing immediate edit bindings: %s", nfsBody)
	}

	// 5. Render create_share modal and ensure error responses stay inline via nasTriggerHasError/shareFormError.
	var shareModalBuf strings.Builder
	if err := srv.web.Render(&shareModalBuf, "modals/create_share.html", srv.buildViewData()); err != nil {
		t.Fatalf("failed rendering modals/create_share.html: %v", err)
	}
	shareModalHTML := shareModalBuf.String()
	for _, expect := range []string{
		`/ui/partials/modals/share_datasets`,
		`hx-target="this"`,
		`nasTriggerHasError`,
		`shareFormError`,
		`hx-swap="outerHTML"`,
	} {
		if !strings.Contains(shareModalHTML, expect) {
			t.Fatalf("modals/create_share.html missing %q", expect)
		}
	}
}

func TestSnapshotRollback_UI_LifecycleAndErrors(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	pools, err := srv.zfs.ListPools()
	if err != nil || len(pools) == 0 {
		t.Fatalf("expected mock pool, got len=%d err=%v", len(pools), err)
	}
	targetDS := pools[0].Name + "/rollbackui"
	if err := srv.zfs.CreateDataset(targetDS, "lz4", "128K"); err != nil {
		t.Fatalf("CreateDataset failed: %v", err)
	}

	// 1. Create older snapshot rb-s1 and newer snapshot rb-s2 via UI endpoint.
	for _, snapName := range []string{"rb-s1", "rb-s2"} {
		form := url.Values{
			"dataset":       {targetDS},
			"snapshot_name": {snapName},
		}
		req := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("create snapshot %s status=%d", snapName, rr.Code)
		}
		body := rr.Body.String()
		if !strings.Contains(body, targetDS+"@"+snapName) {
			t.Fatalf("created snapshot %s missing from returned partial", snapName)
		}
		if strings.Contains(body, `hx-swap="morph"`) {
			t.Fatalf("snapshots partial still contains hx-swap=\"morph\"")
		}
	}

	// 2. Clone newer snapshot rb-s2 -> rolling back to rb-s1 must fail cleanly with error toast.
	cloneTarget := pools[0].Name + "/rollbackclone"
	cloneForm := url.Values{
		"snapshot":       {targetDS + "@rb-s2"},
		"target_dataset": {cloneTarget},
	}
	cloneReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/clone", strings.NewReader(cloneForm.Encode()))
	cloneReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cloneRR := httptest.NewRecorder()
	handler.ServeHTTP(cloneRR, cloneReq)
	if cloneRR.Code != http.StatusOK || strings.Contains(cloneRR.Header().Get("HX-Trigger"), `"error"`) {
		t.Fatalf("clone failed unexpectedly: status=%d trigger=%s", cloneRR.Code, cloneRR.Header().Get("HX-Trigger"))
	}

	blockedReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/rollback", strings.NewReader(url.Values{"snapshot": {targetDS + "@rb-s1"}}.Encode()))
	blockedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	blockedRR := httptest.NewRecorder()
	handler.ServeHTTP(blockedRR, blockedReq)
	blockedTrig := blockedRR.Header().Get("HX-Trigger")
	if !strings.Contains(blockedTrig, `"error"`) || !strings.Contains(blockedTrig, "dependent clone") {
		t.Fatalf("expected clone-blocked rollback error toast, got: %s", blockedTrig)
	}
	if !strings.Contains(blockedRR.Body.String(), targetDS+"@rb-s2") {
		t.Fatalf("newer snapshot rb-s2 should remain when rollback fails")
	}

	// 3. Remove clone, then roll back to rb-s1 -> succeeds and removes rb-s2 immediately in HTML.
	if err := srv.zfs.DestroyDataset(cloneTarget); err != nil {
		t.Fatalf("DestroyDataset clone failed: %v", err)
	}

	rbReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/rollback", strings.NewReader(url.Values{"snapshot": {targetDS + "@rb-s1"}}.Encode()))
	rbReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rbRR := httptest.NewRecorder()
	handler.ServeHTTP(rbRR, rbReq)
	rbTrig := rbRR.Header().Get("HX-Trigger")
	for _, wantTrig := range []string{`"success"`, `"snapshotUpdate"`, `"datasetUpdate"`, `rolled back`} {
		if !strings.Contains(rbTrig, wantTrig) {
			t.Fatalf("expected HX-Trigger to contain %s, got: %s", wantTrig, rbTrig)
		}
	}
	rbBody := rbRR.Body.String()
	if !strings.Contains(rbBody, targetDS+"@rb-s1") {
		t.Fatalf("expected rollback target snapshot rb-s1 to remain in HTML")
	}
	if strings.Contains(rbBody, targetDS+"@rb-s2") {
		t.Fatalf("expected newer snapshot rb-s2 to be removed immediately after rollback")
	}
}

func TestUI_ExportedPoolAppearsInImportModalAndReimports(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	pools, _ := srv.zfs.ListPools()
	if len(pools) == 0 {
		t.Fatalf("expected mock pool to exist initially")
	}
	targetPool := pools[0].Name

	// Export pool via UI action
	expReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/export", strings.NewReader(url.Values{"pool": {targetPool}}.Encode()))
	expReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	expRR := httptest.NewRecorder()
	handler.ServeHTTP(expRR, expReq)
	if expRR.Code != http.StatusOK || !strings.Contains(expRR.Header().Get("HX-Trigger"), "poolUpdate") {
		t.Fatalf("export failed: %d %s", expRR.Code, expRR.Header().Get("HX-Trigger"))
	}

	// Verify exported pool immediately appears in /ui/partials/modals/importable_pools
	impListReq := httptest.NewRequest("GET", "/ui/partials/modals/importable_pools", nil)
	impListRR := httptest.NewRecorder()
	handler.ServeHTTP(impListRR, impListReq)
	if impListRR.Code != http.StatusOK || !strings.Contains(impListRR.Body.String(), targetPool) {
		t.Fatalf("expected exported pool %q in importable_pools partial, got %d: %s", targetPool, impListRR.Code, impListRR.Body.String())
	}

	// Re-import via UI action and verify it disappears from importable_pools and returns to pools
	impReq := httptest.NewRequest("POST", "/ui/actions/zfs/pools/import", strings.NewReader(url.Values{"name_or_id": {targetPool}}.Encode()))
	impReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	impRR := httptest.NewRecorder()
	handler.ServeHTTP(impRR, impReq)
	if impRR.Code != http.StatusOK || !strings.Contains(impRR.Body.String(), targetPool) {
		t.Fatalf("import failed or pool missing from response: %d %s", impRR.Code, impRR.Header().Get("HX-Trigger"))
	}

	afterReq := httptest.NewRequest("GET", "/ui/partials/modals/importable_pools", nil)
	afterRR := httptest.NewRecorder()
	handler.ServeHTTP(afterRR, afterReq)
	if strings.Contains(afterRR.Body.String(), `data-pool-name="`+targetPool+`"`) {
		t.Fatalf("did not expect re-imported pool %q to remain in importable_pools", targetPool)
	}
}

func TestUI_SnapshotRollbackTreeAndChildWarning(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// Create a recursive snapshot on DATA (which has nested datasets DATA/Fileshare, etc.)
	snapForm := url.Values{
		"dataset":       {"DATA"},
		"snapshot_name": {"docker-like-snap"},
		"recursive":     {"true"},
	}
	snapReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots", strings.NewReader(snapForm.Encode()))
	snapReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	snapRR := httptest.NewRecorder()
	handler.ServeHTTP(snapRR, snapReq)
	if snapRR.Code != http.StatusOK {
		t.Fatalf("snapshot create failed: %d", snapRR.Code)
	}
	if !strings.Contains(snapRR.Body.String(), "Rollback Tree") {
		t.Fatalf("expected 'Rollback Tree' button for parent snapshot with matching children, got:\n%s", snapRR.Body.String())
	}

	// Non-recursive rollback of DATA@docker-like-snap must warn about untouched child datasets
	rbSingleReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/rollback", strings.NewReader(url.Values{
		"snapshot": {"DATA@docker-like-snap"},
	}.Encode()))
	rbSingleReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rbSingleRR := httptest.NewRecorder()
	handler.ServeHTTP(rbSingleRR, rbSingleReq)
	if rbSingleRR.Code != http.StatusOK || !strings.Contains(rbSingleRR.Header().Get("HX-Trigger"), "child datasets unchanged") {
		t.Fatalf("expected child datasets unchanged note in HX-Trigger, got: %s", rbSingleRR.Header().Get("HX-Trigger"))
	}

	// Recursive tree rollback must roll back parent and child snapshots cleanly
	rbTreeReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/rollback", strings.NewReader(url.Values{
		"snapshot":  {"DATA@docker-like-snap"},
		"recursive": {"true"},
	}.Encode()))
	rbTreeReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rbTreeRR := httptest.NewRecorder()
	handler.ServeHTTP(rbTreeRR, rbTreeReq)
	if rbTreeRR.Code != http.StatusOK || !strings.Contains(rbTreeRR.Header().Get("HX-Trigger"), "rolled back recursively") {
		t.Fatalf("expected recursive rollback toast in HX-Trigger, got: %s", rbTreeRR.Header().Get("HX-Trigger"))
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestUI_AuditFixes_ServicesDiskDrawerDangerDestroyAndCloudSync(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Services partial renders real service rows
	svcReq := httptest.NewRequest("GET", "/ui/partials/services", nil)
	svcRR := httptest.NewRecorder()
	handler.ServeHTTP(svcRR, svcReq)
	if svcRR.Code != http.StatusOK || !strings.Contains(svcRR.Body.String(), "smbd.service") || !strings.Contains(svcRR.Body.String(), "nfs-kernel-server.service") {
		t.Fatalf("GET /ui/partials/services failed: code=%d body=%s", svcRR.Code, svcRR.Body.String())
	}

	// 2. Disk drawer actions work with both 'device'/'seconds' and 'path'/'timeout_minutes'
	allDisks, _ := srv.disks.ListDisks()
	if len(allDisks) == 0 {
		t.Fatalf("expected mock disks")
	}
	targetDisk := allDisks[0]
	for _, tc := range []struct {
		endpoint string
		form     url.Values
	}{
		{"/ui/actions/disks/spindown", url.Values{"device": {targetDisk.Path}, "seconds": {"1800"}}},
		{"/ui/actions/disks/apm", url.Values{"device": {targetDisk.Path}, "level": {"127"}}},
		{"/ui/actions/disks/locate", url.Values{"device": {targetDisk.Path}}},
		{"/ui/actions/disks/smart-test", url.Values{"device": {targetDisk.Path}, "type": {"short"}}},
		{"/ui/actions/disks/standby", url.Values{"device": {targetDisk.Path}}},
	} {
		req := httptest.NewRequest("POST", tc.endpoint, strings.NewReader(tc.form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || strings.Contains(rr.Header().Get("HX-Trigger"), `"type":"error"`) {
			t.Fatalf("POST %s failed: code=%d trig=%s", tc.endpoint, rr.Code, rr.Header().Get("HX-Trigger"))
		}
	}

	// 3. Danger destroy with type=dataset returns #datasets-container (not #pools-container)
	_ = srv.zfs.CreateDataset("DATA/audit-del", "lz4", "128K")
	delReq := httptest.NewRequest("POST", "/ui/actions/zfs/destroy", strings.NewReader(url.Values{
		"type": {"dataset"},
		"name": {"DATA/audit-del"},
	}.Encode()))
	delReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	delRR := httptest.NewRecorder()
	handler.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusOK || !strings.Contains(delRR.Body.String(), `id="datasets-container"`) {
		t.Fatalf("dataset danger destroy must render #datasets-container, got code=%d body=%s", delRR.Code, delRR.Body.String()[:min(300, delRR.Body.Len())])
	}

	// 4. CloudSync API preserves enabled=false and UI save creates a task with "Never" LastRun
	csApiReq := httptest.NewRequest("POST", "/api/v1/cloudsync/jobs", strings.NewReader(`{"name":"disabled-job","source_path":"/mnt/DATA","remote_target":"b2_backup:test","schedule":"0 2 * * *","enabled":false}`))
	csApiReq.Header.Set("Content-Type", "application/json")
	csApiRR := httptest.NewRecorder()
	handler.ServeHTTP(csApiRR, csApiReq)
	if csApiRR.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/cloudsync/jobs failed: %d %s", csApiRR.Code, csApiRR.Body.String())
	}

	csPartialReq := httptest.NewRequest("GET", "/ui/partials/cloudsync", nil)
	csPartialRR := httptest.NewRecorder()
	handler.ServeHTTP(csPartialRR, csPartialReq)
	csHTML := csPartialRR.Body.String()
	if !strings.Contains(csHTML, "Disabled") || !strings.Contains(csHTML, "Never") {
		t.Fatalf("expected disabled/unrun CloudSync job to show 'Disabled' and 'Never', got:\n%s", csHTML)
	}
}

func TestUI_CloudSync_RemotesAndTransferModesLifecycle(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Get remotes dropdown partial
	remotesReq := httptest.NewRequest("GET", "/ui/partials/modals/cloudsync_remotes", nil)
	remotesRR := httptest.NewRecorder()
	handler.ServeHTTP(remotesRR, remotesReq)
	if remotesRR.Code != http.StatusOK {
		t.Fatalf("GET /ui/partials/modals/cloudsync_remotes returned status %d", remotesRR.Code)
	}

	// 2. Add SFTP remote "hetzner_box"
	sftpForm := url.Values{
		"name": {"hetzner_box"},
		"type": {"sftp"},
		"host": {"u123456.your-storagebox.de"},
		"user": {"u123456"},
		"port": {"23"},
		"pass": {"secret123"},
	}
	sftpReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/remotes/save", strings.NewReader(sftpForm.Encode()))
	sftpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sftpRR := httptest.NewRecorder()
	handler.ServeHTTP(sftpRR, sftpReq)
	if sftpRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/remotes/save (sftp) returned %d: %s", sftpRR.Code, sftpRR.Body.String())
	}
	if !strings.Contains(sftpRR.Body.String(), "hetzner_box") {
		t.Errorf("Expected cloudsync partial to contain 'hetzner_box', got: %s", sftpRR.Body.String())
	}

	// 3. Test Remote connection
	testReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/remotes/test?name=hetzner_box", nil)
	testRR := httptest.NewRecorder()
	handler.ServeHTTP(testRR, testReq)
	if testRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/remotes/test returned %d", testRR.Code)
	}

	// 4. Add Crypt remote "hetzner_box_crypt"
	cryptForm := url.Values{
		"name":     {"hetzner_box_crypt"},
		"type":     {"crypt"},
		"remote":   {"hetzner_box:Backup"},
		"password": {"MySuperSecretCryptPassphrase"},
		"salt":     {"MySalt456"},
	}
	cryptReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/remotes/save", strings.NewReader(cryptForm.Encode()))
	cryptReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cryptRR := httptest.NewRecorder()
	handler.ServeHTTP(cryptRR, cryptReq)
	if cryptRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/remotes/save (crypt) returned %d", cryptRR.Code)
	}

	// 5. Create Cloud Sync Task with inline client-side encryption and filename encryption off:
	jobForm := url.Values{
		"description":         {"Encrypted Documents Backup"},
		"source_path":         {"/mnt/DATA/docs"},
		"remote_credential":   {"hetzner_box"},
		"remote_path":         {"documents"},
		"direction":           {"PUSH"},
		"transfer_mode":       {"SYNC"},
		"dry_run":             {"true"},
		"encryption_enabled":  {"true"},
		"encryption_password": {"MasterKeyPassphrase123"},
		"encryption_salt":     {"Salt456"},
		"filename_encryption": {"off"},
		"bandwidth_limit":     {"20M"},
		"schedule":            {"0 3 * * *"},
		"enabled":             {"true"},
	}
	jobReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/save", strings.NewReader(jobForm.Encode()))
	jobReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	jobRR := httptest.NewRecorder()
	handler.ServeHTTP(jobRR, jobReq)
	if jobRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/save returned %d", jobRR.Code)
	}
	jobHTML := jobRR.Body.String()
	if !strings.Contains(jobHTML, "Encrypted Documents Backup") || !strings.Contains(jobHTML, "PLAIN-NAMES") {
		t.Errorf("Expected job table to show 'Encrypted Documents Backup' and 'PLAIN-NAMES', got: %s", jobHTML)
	}

	// 6. Test Abort Cloud Sync action
	abortReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/abort?id=job-1", nil)
	abortRR := httptest.NewRecorder()
	handler.ServeHTTP(abortRR, abortReq)
	if abortRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/cloudsync/abort returned %d", abortRR.Code)
	}

	// 7. Delete the Crypt remote
	delReq := httptest.NewRequest("DELETE", "/ui/actions/cloudsync/remotes/delete?name=hetzner_box_crypt", nil)
	delRR := httptest.NewRecorder()
	handler.ServeHTTP(delRR, delReq)
	if delRR.Code != http.StatusOK {
		t.Fatalf("DELETE /ui/actions/cloudsync/remotes/delete returned %d", delRR.Code)
	}
}

func TestUI_LiveUsedDisplayAndPollingWiring(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Root page must load /static/app.js so window.currentTab & nasRefreshTab are active on first paint.
	sessToken, err := srv.createSession("root", "admin")
	if err != nil {
		t.Fatalf("createSession failed: %v", err)
	}
	rootReq := httptest.NewRequest("GET", "/", nil)
	rootReq.AddCookie(&http.Cookie{Name: "nas_user", Value: "root"})
	rootReq.AddCookie(&http.Cookie{Name: "nas_session", Value: sessToken})
	rootRR := httptest.NewRecorder()
	handler.ServeHTTP(rootRR, rootReq)
	if rootRR.Code != http.StatusOK || !strings.Contains(rootRR.Body.String(), `<script src="/static/app.js"></script>`) {
		t.Fatalf("GET / must serve layout with /static/app.js, got status=%d", rootRR.Code)
	}

	// 2. Dynamic Used updates on datasets/system partials reflect fresh ZFS state without caching.
	if err := srv.zfs.CreateDataset("DATA/used-probe", "lz4", "128K"); err != nil {
		t.Fatalf("CreateDataset failed: %v", err)
	}
	dsReq1 := httptest.NewRequest("GET", "/ui/partials/datasets", nil)
	dsRR1 := httptest.NewRecorder()
	handler.ServeHTTP(dsRR1, dsReq1)
	if dsRR1.Code != http.StatusOK || !strings.Contains(dsRR1.Body.String(), "row-ds-DATA_used-probe") {
		t.Fatalf("initial datasets partial missing new dataset: status=%d", dsRR1.Code)
	}

	sysReq1 := httptest.NewRequest("GET", "/ui/partials/system", nil)
	sysRR1 := httptest.NewRecorder()
	handler.ServeHTTP(sysRR1, sysReq1)
	if sysRR1.Code != http.StatusOK || !strings.Contains(sysRR1.Body.String(), "DATA/used-probe") {
		t.Fatalf("system metrics partial missing DATA/used-probe: status=%d", sysRR1.Code)
	}

	// 3. Snapshot create / rollback / destroy must broadcast datasetUpdate & poolUpdate for live Used refresh.
	snapReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots", strings.NewReader(url.Values{
		"dataset":       {"DATA/used-probe"},
		"snapshot_name": {"snap1"},
	}.Encode()))
	snapReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	snapRR := httptest.NewRecorder()
	handler.ServeHTTP(snapRR, snapReq)
	trig := snapRR.Header().Get("HX-Trigger")
	for _, want := range []string{"snapshotUpdate", "datasetUpdate", "poolUpdate"} {
		if !strings.Contains(trig, want) {
			t.Fatalf("snapshot create HX-Trigger missing %q: %s", want, trig)
		}
	}

	rbReq := httptest.NewRequest("POST", "/ui/actions/zfs/snapshots/rollback", strings.NewReader(url.Values{
		"snapshot": {"DATA/used-probe@snap1"},
	}.Encode()))
	rbReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rbRR := httptest.NewRecorder()
	handler.ServeHTTP(rbRR, rbReq)
	rbTrig := rbRR.Header().Get("HX-Trigger")
	for _, want := range []string{"snapshotUpdate", "datasetUpdate", "poolUpdate"} {
		if !strings.Contains(rbTrig, want) {
			t.Fatalf("snapshot rollback HX-Trigger missing %q: %s", want, rbTrig)
		}
	}
}

func TestUI_ZfsArcConfigurationLifecycle(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. UI partial endpoints render cleanly
	for _, ep := range []string{"/ui/partials/arc", "/ui/partials/arc-stats"} {
		req := httptest.NewRequest("GET", ep, nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || rr.Body.Len() == 0 {
			t.Fatalf("GET %s failed: %d", ep, rr.Code)
		}
	}

	// 2. Invalid ARC size (too small) returns error toast cleanly
	badReq := httptest.NewRequest("POST", "/ui/actions/system/arc", strings.NewReader(url.Values{
		"max_value": {"16"},
		"max_unit":  {"MiB"},
	}.Encode()))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRR := httptest.NewRecorder()
	handler.ServeHTTP(badRR, badReq)
	if !strings.Contains(badRR.Header().Get("HX-Trigger"), `"type":"error"`) {
		t.Fatalf("expected error toast for max < 64 MiB, got: %s", badRR.Header().Get("HX-Trigger"))
	}

	// 3. Valid ARC tuning via UI action persists, returns arcUpdate + nasRefresh, and shows on JSON API & Dashboard
	setReq := httptest.NewRequest("POST", "/ui/actions/system/arc", strings.NewReader(url.Values{
		"max_value": {"4"},
		"max_unit":  {"GiB"},
		"min_value": {"512"},
		"min_unit":  {"MiB"},
	}.Encode()))
	setReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setRR := httptest.NewRecorder()
	handler.ServeHTTP(setRR, setReq)
	trig := setRR.Header().Get("HX-Trigger")
	if setRR.Code != http.StatusOK || !strings.Contains(trig, "arcUpdate") || !strings.Contains(trig, "nasRefresh") || !strings.Contains(setRR.Body.String(), "4 GiB") {
		t.Fatalf("POST /ui/actions/system/arc failed: code=%d trig=%s", setRR.Code, trig)
	}

	apiGetReq := httptest.NewRequest("GET", "/api/v1/system/arc", nil)
	apiGetRR := httptest.NewRecorder()
	handler.ServeHTTP(apiGetRR, apiGetReq)
	if apiGetRR.Code != http.StatusOK || !strings.Contains(apiGetRR.Body.String(), `"max_input_value":"4"`) {
		t.Fatalf("GET /api/v1/system/arc mismatch: %d %s", apiGetRR.Code, apiGetRR.Body.String())
	}

	// 4. Reset to Auto restores Auto defaults
	rstReq := httptest.NewRequest("POST", "/ui/actions/system/arc", strings.NewReader(url.Values{"action": {"reset"}}.Encode()))
	rstReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rstRR := httptest.NewRecorder()
	handler.ServeHTTP(rstRR, rstReq)
	if rstRR.Code != http.StatusOK || !strings.Contains(rstRR.Body.String(), "Auto") {
		t.Fatalf("reset ARC failed: %d", rstRR.Code)
	}
}

func TestUI_DiskPowerSettingsDoNotRevertAcrossRenders(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Set sdc Adv. Power Management to "Disabled" and Spindown to Always On (0)
	apmReq := httptest.NewRequest("POST", "/ui/actions/disks/apm", strings.NewReader(url.Values{
		"path":  {"/dev/sdc"},
		"level": {"Disabled"},
	}.Encode()))
	apmReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	apmRR := httptest.NewRecorder()
	handler.ServeHTTP(apmRR, apmReq)
	if apmRR.Code != http.StatusOK || strings.Contains(apmRR.Header().Get("HX-Trigger"), `"type":"error"`) {
		t.Fatalf("POST /ui/actions/disks/apm failed: code=%d trig=%s", apmRR.Code, apmRR.Header().Get("HX-Trigger"))
	}

	spReq := httptest.NewRequest("POST", "/ui/actions/disks/spindown", strings.NewReader(url.Values{
		"path":            {"/dev/sdc"},
		"timeout_minutes": {"0"},
	}.Encode()))
	spReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	spRR := httptest.NewRecorder()
	handler.ServeHTTP(spRR, spReq)
	if spRR.Code != http.StatusOK || !strings.Contains(spRR.Header().Get("HX-Trigger"), "Always On") {
		t.Fatalf("POST /ui/actions/disks/spindown (0) failed: code=%d trig=%s", spRR.Code, spRR.Header().Get("HX-Trigger"))
	}

	// 2. Subsequent background polls (/ui/partials/disks) and rescan (/api/v1/disks?rescan=true) must keep Disabled + Always On
	rescanReq := httptest.NewRequest("GET", "/api/v1/disks?rescan=true", nil)
	rescanRR := httptest.NewRecorder()
	handler.ServeHTTP(rescanRR, rescanReq)
	if rescanRR.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/disks?rescan=true failed: %d", rescanRR.Code)
	}

	pollReq := httptest.NewRequest("GET", "/ui/partials/disks", nil)
	pollRR := httptest.NewRecorder()
	handler.ServeHTTP(pollRR, pollReq)
	if pollRR.Code != http.StatusOK {
		t.Fatalf("GET /ui/partials/disks failed: %d", pollRR.Code)
	}
	body := pollRR.Body.String()
	// Both inline table row (#row-disk-sdc) and expandable detail row (#row-disk-detail-sdc) expose editable controls and persist selections.
	mainRowIdx := strings.Index(body, `id="row-disk-sdc"`)
	if mainRowIdx < 0 {
		t.Fatalf("missing sdc main row")
	}
	mainRowSection := body[mainRowIdx:]
	if trEnd := strings.Index(mainRowSection, `</tr>`); trEnd > 0 {
		mainRowSection = mainRowSection[:trEnd]
	}
	if !strings.Contains(mainRowSection, `name="timeout_minutes"`) || !strings.Contains(mainRowSection, `name="level"`) || !strings.Contains(mainRowSection, `/ui/actions/disks/standby`) {
		t.Fatalf("expected inline standby/APM/standby-now controls in #row-disk-sdc, got: %s", mainRowSection)
	}
	if !strings.Contains(mainRowSection, `<option value="0" selected>Always On</option>`) || !strings.Contains(mainRowSection, `<option value="Disabled" selected>Disabled`) {
		t.Fatalf("expected inline row selects to keep Always On + Disabled selected, got: %s", mainRowSection)
	}

	rowIdx := strings.Index(body, `id="row-disk-detail-sdc"`)
	if rowIdx < 0 {
		t.Fatalf("missing sdc detail row")
	}
	sdcSection := body[rowIdx:]
	if trEnd := strings.Index(sdcSection, `</tr>`); trEnd > 0 {
		sdcSection = sdcSection[:trEnd]
	}
	if !strings.Contains(sdcSection, `<option value="Disabled" selected>Disabled`) {
		t.Fatalf("expected sdc APM select to keep Disabled selected after rescan & poll, got: %s", sdcSection)
	}
	if strings.Contains(sdcSection, `<option value="128" selected>`) {
		t.Fatalf("expected sdc APM select NOT to revert to 128 selected, got: %s", sdcSection)
	}
	if !strings.Contains(sdcSection, `<option value="0" selected>Always On</option>`) {
		t.Fatalf("expected sdc Spindown select to keep Always On selected, got: %s", sdcSection)
	}
}

func TestUI_SnapshotsGroupedByPoolAndPagination(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	for i := 1; i <= 15; i++ {
		_ = srv.zfs.CreateSnapshot("DATA", fmt.Sprintf("test-snap-%02d", i))
	}
	_ = srv.zfs.CreateSnapshot("SSD-MIRROR/fast", "test-fast-01")

	req := httptest.NewRequest("GET", "/ui/partials/snapshots", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /ui/partials/snapshots, got %d", rr.Code)
	}

	body := rr.Body.String()
	if !strings.Contains(body, `Pool: <strong class="text-blue">DATA</strong>`) {
		t.Fatalf("expected pool DATA table in body: %s", body)
	}
	if !strings.Contains(body, `Pool: <strong class="text-blue">SSD-MIRROR</strong>`) {
		t.Fatalf("expected pool SSD-MIRROR table in body: %s", body)
	}
	if !strings.Contains(body, "table-pagination") {
		t.Fatalf("expected table-pagination container in body: %s", body)
	}
	if !strings.Contains(body, `Page <span class="text-white">1</span> of <span class="text-white">2</span>`) {
		t.Fatalf("expected page 1 of 2 in body: %s", body)
	}
	if !strings.Contains(body, `Showing <span class="font-mono text-white">1</span> - <span class="font-mono text-white">10</span> of <span class="font-mono text-white">16</span> snapshots`) {
		t.Fatalf("expected showing 1 - 10 of 16 in body: %s", body)
	}
	if !strings.Contains(body, `hx-get="/ui/partials/snapshots?pool=DATA&page=2"`) {
		t.Fatalf("expected next page link in body: %s", body)
	}

	// Verify Page 2 via query params
	req2 := httptest.NewRequest("GET", "/ui/partials/snapshots?pool=DATA&page=2", nil)
	rr2 := httptest.NewRecorder()
	handler.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from page 2, got %d", rr2.Code)
	}
	body2 := rr2.Body.String()
	if !strings.Contains(body2, `Showing <span class="font-mono text-white">11</span> - <span class="font-mono text-white">16</span> of <span class="font-mono text-white">16</span> snapshots`) {
		t.Fatalf("expected showing 11 - 16 of 16 on page 2: %s", body2)
	}
	if !strings.Contains(body2, `Page <span class="text-white">2</span> of <span class="text-white">2</span>`) {
		t.Fatalf("expected page 2 of 2 in body: %s", body2)
	}
}

func TestUI_FaviconServed(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Check /login contains favicon link
	req := httptest.NewRequest("GET", "/login", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /login, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `/static/favicon.svg`) {
		t.Fatalf("expected /static/favicon.svg in /login head")
	}

	// 2. Check /favicon.ico returns 200 with image/x-icon
	icoReq := httptest.NewRequest("GET", "/favicon.ico", nil)
	icoRR := httptest.NewRecorder()
	handler.ServeHTTP(icoRR, icoReq)
	if icoRR.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /favicon.ico, got %d", icoRR.Code)
	}
	if icoRR.Header().Get("Content-Type") != "image/x-icon" {
		t.Fatalf("expected Content-Type image/x-icon, got %s", icoRR.Header().Get("Content-Type"))
	}

	// 3. Check /static/favicon.svg returns 200
	svgReq := httptest.NewRequest("GET", "/static/favicon.svg", nil)
	svgRR := httptest.NewRecorder()
	handler.ServeHTTP(svgRR, svgReq)
	if svgRR.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /static/favicon.svg, got %d", svgRR.Code)
	}
}

func TestUI_SetUserPasswordAndFixPermissions(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Set User Password
	form := url.Values{
		"username": {"testuser"},
		"password": {"newsecretpass"},
	}
	req := httptest.NewRequest("POST", "/ui/actions/shares/users/password", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /ui/actions/shares/users/password, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "users-container") {
		t.Fatalf("expected users-container in response, got %s", rr.Body.String())
	}

	// 2. Fix Share Permissions
	fixReq := httptest.NewRequest("POST", "/ui/actions/shares/smb/fix-permissions?name=Media", nil)
	fixRR := httptest.NewRecorder()
	handler.ServeHTTP(fixRR, fixReq)
	if fixRR.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from fix-permissions, got %d", fixRR.Code)
	}
	if !strings.Contains(fixRR.Body.String(), "shares-container") {
		t.Fatalf("expected shares-container in response, got %s", fixRR.Body.String())
	}

	// 3. Fix NFS Export Permissions
	nfsReq := httptest.NewRequest("POST", "/ui/actions/shares/nfs/fix-permissions?path=/mnt/DATA/Backup", nil)
	nfsRR := httptest.NewRecorder()
	handler.ServeHTTP(nfsRR, nfsReq)
	if nfsRR.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from nfs fix-permissions, got %d", nfsRR.Code)
	}
	if !strings.Contains(nfsRR.Body.String(), "shares-container") {
		t.Fatalf("expected shares-container in response, got %s", nfsRR.Body.String())
	}
}

func TestUI_Security_PasswordVerificationAndActionProtection(t *testing.T) {
	srv := createTestServer(t)
	srv.cfg.AuthToken = "super-secret-nas-token"
	handler := srv.Routes()

	// 1. Unauthenticated access to /ui/actions/* and /ui/partials/* must be rejected when AuthToken is set
	unauthAction := httptest.NewRequest("DELETE", "/ui/actions/zfs/destroy?pool=DATA", nil)
	unauthActionRR := httptest.NewRecorder()
	handler.ServeHTTP(unauthActionRR, unauthAction)
	if unauthActionRR.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for unauthenticated /ui/actions/zfs/destroy, got %d", unauthActionRR.Code)
	}

	unauthPartial := httptest.NewRequest("GET", "/ui/partials/cloudsync-tasks", nil)
	unauthPartialRR := httptest.NewRecorder()
	handler.ServeHTTP(unauthPartialRR, unauthPartial)
	if unauthPartialRR.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for unauthenticated /ui/partials/cloudsync-tasks, got %d", unauthPartialRR.Code)
	}

	// 2. Login with empty password or wrong password must fail (even when AuthToken == "")
	srv.cfg.AuthToken = ""
	emptyLogin := url.Values{"username": {"root"}, "password": {""}}
	emptyReq := httptest.NewRequest("POST", "/login", strings.NewReader(emptyLogin.Encode()))
	emptyReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	emptyRR := httptest.NewRecorder()
	handler.ServeHTTP(emptyRR, emptyReq)
	if loc := emptyRR.Header().Get("Location"); !strings.Contains(loc, "/login?error=invalid") {
		t.Fatalf("expected redirect to /login?error=invalid on empty password, got %q", loc)
	}
	for _, c := range emptyRR.Result().Cookies() {
		if c.MaxAge > 0 || c.Value != "" {
			t.Fatalf("expected cleared cookies on empty password login, got %+v", c)
		}
	}

	wrongLogin := url.Values{"username": {"root"}, "password": {"wrong-password"}}
	wrongReq := httptest.NewRequest("POST", "/login", strings.NewReader(wrongLogin.Encode()))
	wrongReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wrongRR := httptest.NewRecorder()
	handler.ServeHTTP(wrongRR, wrongReq)
	if loc := wrongRR.Header().Get("Location"); !strings.Contains(loc, "/login?error=invalid") {
		t.Fatalf("expected redirect to /login?error=invalid on wrong password, got %q", loc)
	}
	for _, c := range wrongRR.Result().Cookies() {
		if c.MaxAge > 0 || c.Value != "" {
			t.Fatalf("expected cleared cookies on wrong password login, got %+v", c)
		}
	}

	wrongUserLogin := url.Values{"username": {"niklas"}, "password": {"any-unconfigured-password"}}
	wrongUserReq := httptest.NewRequest("POST", "/login", strings.NewReader(wrongUserLogin.Encode()))
	wrongUserReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wrongUserRR := httptest.NewRecorder()
	handler.ServeHTTP(wrongUserRR, wrongUserReq)
	if loc := wrongUserRR.Header().Get("Location"); !strings.Contains(loc, "/login?error=invalid") {
		t.Fatalf("expected redirect to /login?error=invalid for unverified user password, got %q", loc)
	}

	srv.cfg.AuthToken = "super-secret-nas-token"

	// 3. Set user password for admin and log in with the correct password
	if err := srv.shares.SetUserPassword("admin", "MyStrongPass123!"); err != nil {
		t.Fatalf("SetUserPassword failed: %v", err)
	}
	goodLogin := url.Values{"username": {"admin"}, "password": {"MyStrongPass123!"}}
	goodReq := httptest.NewRequest("POST", "/login", strings.NewReader(goodLogin.Encode()))
	goodReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	goodRR := httptest.NewRecorder()
	handler.ServeHTTP(goodRR, goodReq)
	cookies := goodRR.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("expected session cookies on valid password login")
	}

	// 4. Create an encrypted CloudSync job and verify neither HTML partial nor JSON API leaks plaintext password/salt
	saveForm := url.Values{
		"description":         {"Encrypted Hetzner Backup"},
		"source_path":         {"/mnt/DATA"},
		"remote_target":       {"hetzner_sftp:/backup"},
		"direction":           {"PUSH"},
		"schedule":            {"0 2 * * *"},
		"enabled":             {"true"},
		"encryption_enabled":  {"true"},
		"encryption_password": {"UltraSecretEncryptionKey999"},
		"encryption_salt":     {"UltraSecretSalt888"},
		"filename_encryption": {"standard"},
	}
	saveReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/save", strings.NewReader(saveForm.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		saveReq.AddCookie(c)
	}
	saveRR := httptest.NewRecorder()
	handler.ServeHTTP(saveRR, saveReq)
	if saveRR.Code != http.StatusOK {
		t.Fatalf("authenticated /ui/actions/cloudsync/save failed: %d", saveRR.Code)
	}
	htmlBody := saveRR.Body.String()
	if strings.Contains(htmlBody, "UltraSecretEncryptionKey999") || strings.Contains(htmlBody, "UltraSecretSalt888") {
		t.Fatalf("CRITICAL: cloudsync_tasks HTML leaked plaintext encryption password or salt!")
	}

	apiReq := httptest.NewRequest("GET", "/api/v1/cloudsync/jobs", nil)
	for _, c := range cookies {
		apiReq.AddCookie(c)
	}
	apiRR := httptest.NewRecorder()
	handler.ServeHTTP(apiRR, apiReq)
	if apiRR.Code != http.StatusOK {
		t.Fatalf("authenticated /api/v1/cloudsync/jobs failed: %d", apiRR.Code)
	}
	if strings.Contains(apiRR.Body.String(), "UltraSecretEncryptionKey999") || strings.Contains(apiRR.Body.String(), "UltraSecretSalt888") {
		t.Fatalf("CRITICAL: /api/v1/cloudsync/jobs JSON leaked plaintext encryption password or salt!")
	}
}

func TestUI_NotificationSettingsSaveAndTest(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	form := url.Values{
		"email_enabled":             {"true"},
		"smtp_host":                 {"smtp.example.org"},
		"smtp_port":                 {"587"},
		"smtp_username":             {"nas@example.org"},
		"smtp_password":             {"smtp-secret-123"},
		"from_address":              {"nas@example.org"},
		"to_address":                {"admin@example.org"},
		"use_tls":                   {"true"},
		"pushover_enabled":          {"true"},
		"pushover_user_key":         {"uQiRzpo4DXghDmr9QzzfQu27cmVRsG"},
		"pushover_app_token":        {"azGDORePK8gMaC0QOYAMyEEuzJnyUi"},
		"pushover_priority":         {"0"},
		"pushover_sound":            {"pushover"},
		"cooldown_minutes":          {"180"},
		"evt_zfs_pool_degraded":     {"true"},
		"evt_cloudsync_failed":      {"true"},
		"evt_cloudsync_completed":   {"true"},
		"evt_auth_login_failed":     {"true"},
	}

	req := httptest.NewRequest("POST", "/ui/actions/notifications/save", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/notifications/save returned %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "smtp.example.org") || strings.Contains(body, "smtp-secret-123") || strings.Contains(body, "azGDORePK8gMaC0QOYAMyEEuzJnyUi") {
		t.Fatalf("unexpected notification settings HTML response (must contain host and never leak plaintext secrets)")
	}

	// Test email channel via HTMX action
	testReq := httptest.NewRequest("POST", "/ui/actions/notifications/test?channel=email", nil)
	testRR := httptest.NewRecorder()
	handler.ServeHTTP(testRR, testReq)
	if testRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/notifications/test?channel=email returned %d", testRR.Code)
	}
	if !strings.Contains(testRR.Body.String(), "DebianNAS Test Notification") {
		t.Fatalf("expected delivery history to include DebianNAS Test Notification")
	}
}

func TestUI_SystemUpdatesCheckAndPartial(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	checkReq := httptest.NewRequest("POST", "/ui/actions/system/updates/check", nil)
	checkRR := httptest.NewRecorder()
	handler.ServeHTTP(checkRR, checkReq)
	if checkRR.Code != http.StatusOK {
		t.Fatalf("POST /ui/actions/system/updates/check failed with %d", checkRR.Code)
	}
	body := checkRR.Body.String()
	if !strings.Contains(body, "system-updates-container") || !strings.Contains(body, "Check for Updates") {
		t.Fatalf("expected system-updates-container markup, got: %s", body)
	}

	apiReq := httptest.NewRequest("GET", "/api/v1/system/updates", nil)
	apiRR := httptest.NewRecorder()
	handler.ServeHTTP(apiRR, apiReq)
	if apiRR.Code != http.StatusOK || !strings.Contains(apiRR.Body.String(), "MrCoopa/Debian-NAS") {
		t.Fatalf("GET /api/v1/system/updates unexpected response: %d %s", apiRR.Code, apiRR.Body.String())
	}
}

func TestSecurity_AuthSessionBypassAndAdminRestriction(t *testing.T) {
	srv := createTestServer(t)
	srv.cfg.AuthToken = "super-secret-token"
	handler := srv.Routes()

	// Create a non-admin storage user
	if err := srv.shares.CreateUser("smbuser", "userpass123", "user"); err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}

	// 1. Forged nas_user cookie MUST NOT bypass /ui/partials/* or /api/v1/*
	for _, ep := range []string{"/ui/partials/system", "/api/v1/system"} {
		req := httptest.NewRequest("GET", ep, nil)
		req.AddCookie(&http.Cookie{Name: "nas_user", Value: "root"})
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for forged nas_user on %s, got %d", ep, rr.Code)
		}
	}

	// 2. Non-admin SMB user MUST NOT be able to sign in to Web-UI
	nonAdminForm := url.Values{"username": {"smbuser"}, "password": {"userpass123"}}
	nonAdminReq := httptest.NewRequest("POST", "/login", strings.NewReader(nonAdminForm.Encode()))
	nonAdminReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	nonAdminRR := httptest.NewRecorder()
	handler.ServeHTTP(nonAdminRR, nonAdminReq)
	if nonAdminRR.Code != http.StatusSeeOther || !strings.Contains(nonAdminRR.Header().Get("Location"), "error=forbidden") {
		t.Fatalf("expected non-admin login to be rejected with error=forbidden, got %d %s", nonAdminRR.Code, nonAdminRR.Header().Get("Location"))
	}

	// 3. Admin login succeeds and issues valid server-side session token (not raw AuthToken)
	adminForm := url.Values{"username": {"root"}, "password": {"super-secret-token"}}
	adminReq := httptest.NewRequest("POST", "/login", strings.NewReader(adminForm.Encode()))
	adminReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	adminRR := httptest.NewRecorder()
	handler.ServeHTTP(adminRR, adminReq)
	if adminRR.Code != http.StatusSeeOther || adminRR.Header().Get("Location") != "/" {
		t.Fatalf("expected admin login redirect to /, got %d %s", adminRR.Code, adminRR.Header().Get("Location"))
	}
	var sessCookie *http.Cookie
	for _, c := range adminRR.Result().Cookies() {
		if c.Name == "nas_session" {
			sessCookie = c
		}
	}
	if sessCookie == nil || sessCookie.Value == "" || sessCookie.Value == srv.cfg.AuthToken {
		t.Fatalf("expected opaque server-side nas_session cookie, got %v", sessCookie)
	}

	// Valid session grants access to protected partial and API
	okReq := httptest.NewRequest("GET", "/ui/partials/system", nil)
	okReq.AddCookie(sessCookie)
	okRR := httptest.NewRecorder()
	handler.ServeHTTP(okRR, okReq)
	if okRR.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid session cookie, got %d", okRR.Code)
	}

	// 4. Logout revokes the server-side session
	logoutReq := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(sessCookie)
	logoutRR := httptest.NewRecorder()
	handler.ServeHTTP(logoutRR, logoutReq)
	if logoutRR.Code != http.StatusOK {
		t.Fatalf("expected 200 on logout, got %d", logoutRR.Code)
	}
	afterLogoutReq := httptest.NewRequest("GET", "/api/v1/system", nil)
	afterLogoutReq.AddCookie(sessCookie)
	afterLogoutRR := httptest.NewRecorder()
	handler.ServeHTTP(afterLogoutRR, afterLogoutReq)
	if afterLogoutRR.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterLogoutRR.Code)
	}
}

func TestSecurity_OriginAndBenchmarkValidation(t *testing.T) {
	if isAllowedOrigin("http://localhost:80.evil.com", "nas.local:8080") {
		t.Fatal("expected http://localhost:80.evil.com to be rejected")
	}
	if !isAllowedOrigin("http://localhost:8080", "nas.local:8080") {
		t.Fatal("expected http://localhost:8080 to be allowed")
	}
	if !isAllowedOrigin("http://nas.local:8080", "nas.local:8080") {
		t.Fatal("expected exact matching host to be allowed")
	}

	srv := createTestServer(t)
	handler := srv.Routes()
	req := httptest.NewRequest("POST", "/api/v1/storage/benchmark", strings.NewReader(`{"target":"/dev/sda:/tmp/x","size_mb":64}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for colon-injected benchmark target, got %d: %s", rr.Code, rr.Body.String())
	}
}

func TestUI_TestNotificationDoesNotOverwriteSavedConfig(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// Save initial config with email enabled and a known SMTP host
	saveForm := url.Values{
		"email_enabled": {"on"},
		"smtp_host":     {"smtp.original.example"},
		"smtp_port":     {"587"},
		"smtp_to":       {"admin@original.example"},
	}
	saveReq := httptest.NewRequest("POST", "/ui/actions/notifications/save", strings.NewReader(saveForm.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRR := httptest.NewRecorder()
	handler.ServeHTTP(saveRR, saveReq)
	if saveRR.Code != http.StatusOK {
		t.Fatalf("save notification config failed: %d", saveRR.Code)
	}

	// Test with transient modified SMTP host
	testForm := url.Values{
		"email_enabled": {"on"},
		"smtp_host":     {"smtp.transient-test.example"},
		"smtp_port":     {"587"},
		"smtp_to":       {"test@transient.example"},
	}
	testReq := httptest.NewRequest("POST", "/ui/actions/notifications/test?channel=email", strings.NewReader(testForm.Encode()))
	testReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	testRR := httptest.NewRecorder()
	handler.ServeHTTP(testRR, testReq)
	if testRR.Code != http.StatusOK {
		t.Fatalf("test notification channel failed: %d", testRR.Code)
	}

	// Persisted config must remain untouched
	cfg := srv.notify.GetSafeConfig()
	if cfg.Email.SMTPHost != "smtp.original.example" {
		t.Fatalf("expected persisted SMTPHost 'smtp.original.example', got %q", cfg.Email.SMTPHost)
	}
}

func TestUI_EnterpriseSmbServiceAndShareLifecycle(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Update global SMB Service & Windows Discovery config via UI action
	cfgForm := url.Values{
		"workgroup":        {"buero-lan"},
		"netbios_name":     {"nas-main"},
		"server_string":    {"Office ZFS NAS"},
		"min_protocol":     {"SMB2"},
		"ntlmv1_auth":      {"false", "true"},
		"server_signing":   {"default"},
		"smb_encryption":   {"desired"},
		"enable_wsdd":      {"false", "true"},
		"local_master":     {"false", "true"},
		"apple_extensions": {"false", "true"},
		"multichannel":     {"false", "true"},
		"enable_homes":     {"false", "true"},
		"homes_path":       {"/mnt/DATA/homes"},
		"aux_params":       {"deadtime = 10"},
	}
	cfgReq := httptest.NewRequest("POST", "/ui/actions/shares/smb/config", strings.NewReader(cfgForm.Encode()))
	cfgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cfgRR := httptest.NewRecorder()
	handler.ServeHTTP(cfgRR, cfgReq)
	if cfgRR.Code != http.StatusOK || !strings.Contains(cfgRR.Body.String(), `\\NAS-MAIN · BUERO-LAN`) || !strings.Contains(cfgRR.Body.String(), `name="ntlmv1_auth" value="true" data-bool-for="ntlmv1_auth" checked`) || !strings.Contains(cfgRR.Body.String(), `name="multichannel" value="true" data-bool-for="multichannel" checked`) || !strings.Contains(cfgRR.Body.String(), `name="enable_homes" value="true" data-bool-for="enable_homes" checked`) {
		t.Fatalf("POST /ui/actions/shares/smb/config failed: status=%d body=%s", cfgRR.Code, cfgRR.Body.String())
	}

	// Verify JSON API reflects updated global SMB config
	apiCfgReq := httptest.NewRequest("GET", "/api/v1/shares/smb/config", nil)
	apiCfgRR := httptest.NewRecorder()
	handler.ServeHTTP(apiCfgRR, apiCfgReq)
	if apiCfgRR.Code != http.StatusOK || !strings.Contains(apiCfgRR.Body.String(), `"workgroup":"BUERO-LAN"`) || !strings.Contains(apiCfgRR.Body.String(), `"ntlmv1_auth":true`) || !strings.Contains(apiCfgRR.Body.String(), `"multichannel":true`) || !strings.Contains(apiCfgRR.Body.String(), `"enable_homes":true`) {
		t.Fatalf("GET /api/v1/shares/smb/config mismatch: %d %s", apiCfgRR.Code, apiCfgRR.Body.String())
	}

	// 2. Create Scanner SMB share with RW + RO users, ForceUser, RecycleBin + Retention, ShadowCopies, AuditLog, AuxParams, ABE, and HostsAllow
	_ = srv.shares.CreateUser("scanner", "ScanPass123!", "user")
	shareForm := url.Values{
		"proto":                  {"smb"},
		"preset":                 {"scanner"},
		"name":                   {"PrinterScans"},
		"path":                   {"/mnt/DATA/Scans"},
		"comment":                {"Kyocera Scan Folder"},
		"access":                 {"restricted"},
		"valid_users":            {"scanner", "niklas"},
		"read_only_users":        {"milena"},
		"force_user":             {"niklas"},
		"perm_mode":              {"0660:2770"},
		"smb_encrypt":            {"off"},
		"hosts_allow":            {"192.168.2.50, 192.168.2.0/24"},
		"recycle_bin":            {"false", "true"},
		"recycle_retention_days": {"30"},
		"shadow_copies":          {"false", "true"},
		"shadow_format":          {"auto-%Y-%m-%d_%H-%M"},
		"audit_log":              {"false", "true"},
		"aux_params":             {"smb2 leases = no"},
		"access_based_enum":      {"false", "true"},
		"veto_files":             {"false", "true"},
		"browseable":             {"false"},
		"enabled":                {"true"},
	}
	saveReq := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(shareForm.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRR := httptest.NewRecorder()
	handler.ServeHTTP(saveRR, saveReq)
	body := saveRR.Body.String()
	for _, want := range []string{"PrinterScans", `\\NAS-MAIN\PrinterScans`, "🖨️ Scanner", "♻️ Recycle (30d)", "🕰️ Shadow Copies", "📝 Audit", "🛡️ ABE", "🙈 Hidden", "🌐 IP Filter", "⚡ Inotify / No-Cache", "Inotify: 1048576 watches", "milena (RO)", "owner: niklas"} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %q in rendered shares_list.html, got:\n%s", want, body)
		}
	}

	// 3. Toggle SMB share Disabled / Enabled and rename share via orig_name
	togReq := httptest.NewRequest("POST", "/ui/actions/shares/smb/toggle?name=PrinterScans", nil)
	togRR := httptest.NewRecorder()
	handler.ServeHTTP(togRR, togReq)
	if togRR.Code != http.StatusOK || !strings.Contains(togRR.Body.String(), ">Disabled<") {
		t.Fatalf("expected Disabled badge after toggle, got status=%d", togRR.Code)
	}

	shareForm.Set("orig_name", "PrinterScans")
	shareForm.Set("name", "OfficeScans")
	renReq := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(shareForm.Encode()))
	renReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	renRR := httptest.NewRecorder()
	handler.ServeHTTP(renRR, renReq)
	if strings.Contains(renRR.Body.String(), `data-name="PrinterScans"`) || !strings.Contains(renRR.Body.String(), `data-name="OfficeScans"`) {
		t.Fatalf("expected share rename PrinterScans -> OfficeScans")
	}

	// 4. Verify Dashboard 4-column quick switch via JSON API
	colReq := httptest.NewRequest("POST", "/api/v1/system/dashboard-layout", strings.NewReader(`{"column_count_only":4}`))
	colReq.Header.Set("Content-Type", "application/json")
	colRR := httptest.NewRecorder()
	handler.ServeHTTP(colRR, colReq)
	if colRR.Code != http.StatusOK || !strings.Contains(colRR.Body.String(), `"column_count":4`) {
		t.Fatalf("expected column_count=4, got %d %s", colRR.Code, colRR.Body.String())
	}

	// 5. Enterprise NFS Service Settings & NFS Export Lifecycle
	nfsCfgForm := url.Values{
		"enable_v3":   {"false", "true"},
		"enable_v4":   {"false", "true"},
		"enable_v41":  {"false", "true"},
		"enable_v42":  {"false", "true"},
		"threads":     {"16"},
		"manage_gids": {"false", "true"},
		"udp_enabled": {"false"},
		"bind_ip":     {"192.168.2.199"},
	}
	nfsCfgReq := httptest.NewRequest("POST", "/ui/actions/shares/nfs/config", strings.NewReader(nfsCfgForm.Encode()))
	nfsCfgReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	nfsCfgRR := httptest.NewRecorder()
	handler.ServeHTTP(nfsCfgRR, nfsCfgReq)
	if nfsCfgRR.Code != http.StatusOK || !strings.Contains(nfsCfgRR.Body.String(), "16 threads") || !strings.Contains(nfsCfgRR.Body.String(), "192.168.2.199") {
		t.Fatalf("POST /ui/actions/shares/nfs/config failed: status=%d", nfsCfgRR.Code)
	}

	nfsForm := url.Values{
		"proto":           {"nfs"},
		"nfs_preset":      {"proxmox"},
		"path":            {"/mnt/DATA/PVEStorage"},
		"nfs_comment":     {"Proxmox Cluster Datastore"},
		"allowed_clients": {"192.168.2.0/24"},
		"access":          {"restricted"},
		"sync_mode":       {"sync"},
		"squash_mode":     {"all_squash"},
		"security":        {"krb5p"},
		"anon_uid":        {"1000"},
		"anon_gid":        {"1000"},
		"crossmnt":        {"false", "true"},
		"insecure_ports":  {"false", "true"},
		"nfs_enabled":     {"true"},
	}
	nfsSaveReq := httptest.NewRequest("POST", "/ui/actions/shares/save", strings.NewReader(nfsForm.Encode()))
	nfsSaveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	nfsSaveRR := httptest.NewRecorder()
	handler.ServeHTTP(nfsSaveRR, nfsSaveReq)
	nfsBody := nfsSaveRR.Body.String()
	for _, want := range []string{"/mnt/DATA/PVEStorage", "🖥️ Proxmox", "crossmnt", "insecure", "sec=krb5p", "all_squash"} {
		if !strings.Contains(nfsBody, want) {
			t.Errorf("expected %q in rendered NFS shares table, got:\n%s", want, nfsBody)
		}
	}

	nfsTogReq := httptest.NewRequest("POST", "/ui/actions/shares/nfs/toggle?path=/mnt/DATA/PVEStorage", nil)
	nfsTogRR := httptest.NewRecorder()
	handler.ServeHTTP(nfsTogRR, nfsTogReq)
	if nfsTogRR.Code != http.StatusOK || !strings.Contains(nfsTogRR.Body.String(), ">Disabled<") {
		t.Fatalf("expected Disabled badge after NFS toggle, got status=%d", nfsTogRR.Code)
	}
}

func TestUI_CloudSyncTransferDetailsModalAndAPI(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	jobs, err := srv.cloudsync.ListJobs()
	if err != nil || len(jobs) == 0 {
		t.Fatalf("expected mock cloud sync jobs, got %d err=%v", len(jobs), err)
	}
	jobID := jobs[0].ID

	// Trigger mock job run to populate LastTransfers
	if err := srv.cloudsync.TriggerJob(jobID); err != nil {
		t.Fatalf("TriggerJob failed: %v", err)
	}
	time.Sleep(1150 * time.Millisecond)

	// 1. JSON API /api/v1/cloudsync/jobs/details
	apiReq := httptest.NewRequest("GET", "/api/v1/cloudsync/jobs/details?id="+url.QueryEscape(jobID), nil)
	apiRR := httptest.NewRecorder()
	handler.ServeHTTP(apiRR, apiReq)
	if apiRR.Code != http.StatusOK || !strings.Contains(apiRR.Body.String(), `"last_transfers"`) || !strings.Contains(apiRR.Body.String(), "vm-101-disk-0.qcow2") {
		t.Fatalf("GET /api/v1/cloudsync/jobs/details mismatch: status=%d body=%s", apiRR.Code, apiRR.Body.String())
	}

	// 2. UI partial /ui/partials/modals/cloudsync_details
	uiReq := httptest.NewRequest("GET", "/ui/partials/modals/cloudsync_details?id="+url.QueryEscape(jobID), nil)
	uiRR := httptest.NewRecorder()
	handler.ServeHTTP(uiRR, uiReq)
	if uiRR.Code != http.StatusOK || !strings.Contains(uiRR.Body.String(), "vm-101-disk-0.qcow2") || !strings.Contains(uiRR.Body.String(), "Copied (replaced existing)") {
		t.Fatalf("GET /ui/partials/modals/cloudsync_details mismatch: status=%d body=%s", uiRR.Code, uiRR.Body.String())
	}

	// 3. Notifications panel renders clickable JobID
	notifReq := httptest.NewRequest("GET", "/ui/partials/notifications", nil)
	notifRR := httptest.NewRecorder()
	handler.ServeHTTP(notifRR, notifReq)
	if notifRR.Code != http.StatusOK || !strings.Contains(notifRR.Body.String(), "openCloudJobDetails('"+jobID+"')") {
		t.Fatalf("notifications panel missing clickable openCloudJobDetails for %s", jobID)
	}

	// 4. Saving Cloud Sync task with use_snapshot=true renders SNAPSHOT badge
	saveForm := url.Values{
		"description":         {"Snap Consistent Backup"},
		"direction":           {"PUSH"},
		"transfer_mode":       {"COPY"},
		"source_path":         {"/mnt/DATA"},
		"remote_credential":   {"hetzner_storagebox"},
		"remote_path":         {"/backup/DATA"},
		"schedule":            {"0 2 * * *"},
		"bandwidth_limit":     {"50M"},
		"enabled":             {"true"},
		"use_snapshot":        {"true"},
		"filename_encryption": {"off"},
	}
	saveReq := httptest.NewRequest("POST", "/ui/actions/cloudsync/save", strings.NewReader(saveForm.Encode()))
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveRR := httptest.NewRecorder()
	handler.ServeHTTP(saveRR, saveReq)
	if saveRR.Code != http.StatusOK || !strings.Contains(saveRR.Body.String(), "SNAPSHOT") || !strings.Contains(saveRR.Body.String(), `data-usesnapshot="true"`) {
		t.Fatalf("expected SNAPSHOT badge and data-usesnapshot=true, got status=%d", saveRR.Code)
	}
}

func TestUI_ServicesNetworkReplicationTLSBackup(t *testing.T) {
	srv := createTestServer(t)
	handler := srv.Routes()

	// 1. Service control & journalctl logs
	svcReq := httptest.NewRequest("POST", "/ui/actions/services/control?unit=smbd.service&action=restart", nil)
	svcRR := httptest.NewRecorder()
	handler.ServeHTTP(svcRR, svcReq)
	if svcRR.Code != http.StatusOK || !strings.Contains(svcRR.Header().Get("HX-Trigger"), "serviceUpdate") {
		t.Fatalf("service control failed: status=%d trig=%s", svcRR.Code, svcRR.Header().Get("HX-Trigger"))
	}

	logsReq := httptest.NewRequest("GET", "/ui/partials/modals/service_logs?unit=smbd.service", nil)
	logsRR := httptest.NewRecorder()
	handler.ServeHTTP(logsRR, logsReq)
	if logsRR.Code != http.StatusOK || !strings.Contains(logsRR.Body.String(), "journalctl -u smbd.service") {
		t.Fatalf("service logs modal failed: status=%d", logsRR.Code)
	}

	// 2. Active SMB Sessions rendered in shares partial & disconnect action works
	sharesReq := httptest.NewRequest("GET", "/ui/partials/shares", nil)
	sharesRR := httptest.NewRecorder()
	handler.ServeHTTP(sharesRR, sharesReq)
	if sharesRR.Code != http.StatusOK || !strings.Contains(sharesRR.Body.String(), "DESKTOP-WORKSTATION") {
		t.Fatalf("expected mock SMB session DESKTOP-WORKSTATION in shares_list, status=%d", sharesRR.Code)
	}
	discReq := httptest.NewRequest("POST", "/ui/actions/shares/smb/disconnect-session?pid=4218", nil)
	discRR := httptest.NewRecorder()
	handler.ServeHTTP(discRR, discReq)
	if discRR.Code != http.StatusOK || !strings.Contains(discRR.Header().Get("HX-Trigger"), "Disconnected SMB client session PID 4218") {
		t.Fatalf("disconnect SMB session failed: status=%d trig=%s", discRR.Code, discRR.Header().Get("HX-Trigger"))
	}

	// 3. Network Interface configuration UI
	netForm := url.Values{
		"name":        {"bond0"},
		"type":        {"bond"},
		"mode":        {"static"},
		"address_cidr": {"192.168.2.200/24"},
		"gateway":     {"192.168.2.1"},
		"dns":         {"192.168.2.1"},
		"mtu":         {"9000"},
		"bond_mode":   {"802.3ad"},
		"bond_slaves": {"ens18", "ens19"},
		"apply_now":   {"true"},
	}
	netReq := httptest.NewRequest("POST", "/ui/actions/system/network/save", strings.NewReader(netForm.Encode()))
	netReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	netRR := httptest.NewRecorder()
	handler.ServeHTTP(netRR, netReq)
	if netRR.Code != http.StatusOK || !strings.Contains(netRR.Body.String(), "192.168.2.200/24") || !strings.Contains(netRR.Body.String(), "MTU 9000") {
		t.Fatalf("network save failed: status=%d body=%s", netRR.Code, netRR.Body.String())
	}

	// 4. ZFS Replication task UI & API
	replForm := url.Values{
		"name":           {"Backup Pool Replica"},
		"source_dataset": {"DATA/Fileshare"},
		"target_dataset": {"MEDIA-12TB/backup"},
		"transport":      {"LOCAL"},
		"recursive":      {"true"},
		"compressed":     {"true"},
		"schedule":       {"0 3 * * *"},
		"enabled":        {"true"},
	}
	replReq := httptest.NewRequest("POST", "/ui/actions/zfs/replication-tasks/save", strings.NewReader(replForm.Encode()))
	replReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	replRR := httptest.NewRecorder()
	handler.ServeHTTP(replRR, replReq)
	if replRR.Code != http.StatusOK || !strings.Contains(replRR.Body.String(), "Backup Pool Replica") {
		t.Fatalf("replication task save failed: status=%d", replRR.Code)
	}

	// 5. HTTPS / TLS settings & Config Backup export
	tlsReq := httptest.NewRequest("POST", "/ui/actions/system/tls", strings.NewReader(url.Values{
		"tls_enabled":   {"true"},
		"https_port":    {"8443"},
		"redirect_http": {"true"},
	}.Encode()))
	tlsReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tlsRR := httptest.NewRecorder()
	handler.ServeHTTP(tlsRR, tlsReq)
	if tlsRR.Code != http.StatusOK || !strings.Contains(tlsRR.Body.String(), "HTTPS Active (:8443)") {
		t.Fatalf("TLS UI save failed: status=%d body=%s", tlsRR.Code, tlsRR.Body.String())
	}

	expReq := httptest.NewRequest("GET", "/ui/actions/system/backup/export", nil)
	expRR := httptest.NewRecorder()
	handler.ServeHTTP(expRR, expReq)
	if expRR.Code != http.StatusOK || expRR.Header().Get("Content-Type") != "application/gzip" || expRR.Body.Len() < 100 {
		t.Fatalf("config backup export failed: status=%d ct=%q len=%d", expRR.Code, expRR.Header().Get("Content-Type"), expRR.Body.Len())
	}
}

func TestUI_PoolWarningNotTriggeredByEventHistory(t *testing.T) {
	srv := createTestServer(t)
	// Record an old/past error event in Event Log while all ZFS pools are ONLINE
	srv.recordEvent("Previous form error", "error")

	vd := srv.buildPartialViewData(viewFetchMask{
		pools: true, disks: true, system: true,
	})
	if vd.HasPoolWarning {
		t.Fatalf("expected HasPoolWarning=false when all pools are healthy despite historical event log errors")
	}
	if vd.HasCriticalAlert {
		t.Fatalf("expected HasCriticalAlert=false when AlertCount=0 despite historical event log errors")
	}

	req := httptest.NewRequest("GET", "/ui/partials/notifications", nil)
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)
	body := rr.Body.String()
	if rr.Code != http.StatusOK {
		t.Fatalf("notifications partial status=%d", rr.Code)
	}
	if strings.Contains(body, "WARN") {
		t.Fatalf("expected healthy pools badge (OK), got WARN in HTML: %s", body)
	}
	if !strings.Contains(body, "OK") {
		t.Fatalf("expected OK in pools status badge, got: %s", body)
	}
}











