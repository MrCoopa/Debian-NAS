package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"debian-nas/internal/config"
	"debian-nas/internal/system"
	"debian-nas/internal/zfs"
)

// ---------------- 1. Services Control & Journalctl Logs ----------------

func (s *Server) handleServiceAction(w http.ResponseWriter, r *http.Request) {
	if s.sys == nil {
		s.errorResponse(w, http.StatusInternalServerError, "System collector not initialized")
		return
	}
	var req struct {
		Unit   string `json:"unit"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if err := s.sys.ControlService(req.Unit, req.Action); err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.recordEvent(fmt.Sprintf("Service %s -> %s", req.Unit, req.Action), "success", "serviceUpdate")
	s.jsonResponse(w, http.StatusOK, map[string]string{"status": "ok", "unit": req.Unit, "action": req.Action})
}

func (s *Server) handleServiceLogs(w http.ResponseWriter, r *http.Request) {
	if s.sys == nil {
		s.errorResponse(w, http.StatusInternalServerError, "System collector not initialized")
		return
	}
	unit := strings.TrimSpace(r.URL.Query().Get("unit"))
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	resolved, logsText, err := s.sys.GetServiceLogs(unit, lines)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]string{"unit": resolved, "logs": logsText})
}

func (s *Server) handleUIActionControlService(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	unit := strings.TrimSpace(r.URL.Query().Get("unit"))
	if unit == "" {
		unit = strings.TrimSpace(r.FormValue("unit"))
	}
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	if action == "" {
		action = strings.TrimSpace(r.FormValue("action"))
	}
	if s.sys == nil {
		s.setHXTrigger(w, "System collector not initialized", "error")
		s.handleUIPartialServices(w, r)
		return
	}
	if err := s.sys.ControlService(unit, action); err != nil {
		s.setHXTrigger(w, err.Error(), "error")
	} else {
		msg := fmt.Sprintf("Service '%s' (%s) executed successfully", unit, action)
		s.recordEvent(msg, "success", "serviceUpdate")
		s.setHXTrigger(w, msg, "success", "serviceUpdate", "nasRefresh")
	}
	s.handleUIPartialServices(w, r)
}

func (s *Server) handleUIPartialModalServiceLogs(w http.ResponseWriter, r *http.Request) {
	unit := strings.TrimSpace(r.URL.Query().Get("unit"))
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	vd := &ViewData{ServiceLogUnit: unit}
	if s.sys == nil {
		vd.ErrorMessage = "System collector not initialized"
	} else if unit == "" {
		vd.ErrorMessage = "Service unit is required"
	} else {
		resolved, text, err := s.sys.GetServiceLogs(unit, lines)
		if err != nil {
			vd.ErrorMessage = err.Error()
		} else {
			vd.ServiceLogUnit = resolved
			vd.ServiceLogsText = text
		}
	}
	s.renderUIPartial(w, "partials/service_logs.html", vd)
}

// ---------------- 2. Active SMB Sessions (smbstatus) ----------------

func (s *Server) handleListSmbSessions(w http.ResponseWriter, r *http.Request) {
	if s.shares == nil {
		s.errorResponse(w, http.StatusInternalServerError, "Shares manager not initialized")
		return
	}
	list, err := s.shares.ListSmbSessions()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, list)
}

func (s *Server) handleDisconnectSmbSession(w http.ResponseWriter, r *http.Request) {
	if s.shares == nil {
		s.errorResponse(w, http.StatusInternalServerError, "Shares manager not initialized")
		return
	}
	var req struct {
		PID string `json:"pid"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	pid := strings.TrimSpace(req.PID)
	if pid == "" {
		pid = strings.TrimSpace(r.URL.Query().Get("pid"))
	}
	if err := s.shares.DisconnectSmbSession(pid); err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]string{"status": "disconnected", "pid": pid})
}

func (s *Server) handleUIActionDisconnectSmbSession(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	pid := strings.TrimSpace(r.URL.Query().Get("pid"))
	if pid == "" {
		pid = strings.TrimSpace(r.FormValue("pid"))
	}
	if s.shares == nil {
		s.setHXTrigger(w, "Shares manager not initialized", "error")
		s.handleUIPartialShares(w, r)
		return
	}
	if err := s.shares.DisconnectSmbSession(pid); err != nil {
		s.setHXTrigger(w, "Failed disconnecting session: "+err.Error(), "error")
	} else {
		msg := fmt.Sprintf("Disconnected SMB client session PID %s", pid)
		s.recordEvent(msg, "info", "shareUpdate")
		s.setHXTrigger(w, msg, "success", "shareUpdate")
	}
	s.handleUIPartialShares(w, r)
}

// ---------------- 3. Network Interface Configuration ----------------

func (s *Server) handleGetNetworkConfigs(w http.ResponseWriter, r *http.Request) {
	if s.sys == nil {
		s.errorResponse(w, http.StatusInternalServerError, "System collector not initialized")
		return
	}
	s.jsonResponse(w, http.StatusOK, s.sys.ListNetworkConfigs())
}

func (s *Server) handleSaveNetworkConfig(w http.ResponseWriter, r *http.Request) {
	if s.sys == nil {
		s.errorResponse(w, http.StatusInternalServerError, "System collector not initialized")
		return
	}
	var req struct {
		system.NetworkInterfaceConfig
		ApplyNow *bool `json:"apply_now"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	apply := true
	if req.ApplyNow != nil {
		apply = *req.ApplyNow
	}
	list, err := s.sys.SaveNetworkConfig(req.NetworkInterfaceConfig, apply)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.recordEvent(fmt.Sprintf("Network interface '%s' saved (%s)", req.Name, req.Mode), "success", "nasRefresh")
	s.jsonResponse(w, http.StatusOK, list)
}

func (s *Server) handleDeleteNetworkConfig(w http.ResponseWriter, r *http.Request) {
	if s.sys == nil {
		s.errorResponse(w, http.StatusInternalServerError, "System collector not initialized")
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	list, err := s.sys.DeleteNetworkConfig(name, true)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, list)
}

func (s *Server) handleUIActionSaveNetworkConfig(w http.ResponseWriter, r *http.Request) {
	if s.sys == nil {
		s.setHXTrigger(w, "System collector not initialized", "error")
		s.handleUIPartialNetwork(w, r)
		return
	}
	_ = r.ParseForm()
	mtu, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("mtu")))
	vlanID, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("vlan_id")))
	applyNow := r.FormValue("apply_now") != "false"

	cfg := system.NetworkInterfaceConfig{
		Name:        strings.TrimSpace(r.FormValue("name")),
		Type:        strings.TrimSpace(r.FormValue("type")),
		Mode:        strings.TrimSpace(r.FormValue("mode")),
		AddressCIDR: strings.TrimSpace(r.FormValue("address_cidr")),
		Gateway:     strings.TrimSpace(r.FormValue("gateway")),
		DNS:         strings.TrimSpace(r.FormValue("dns")),
		MTU:         mtu,
		BondMode:    strings.TrimSpace(r.FormValue("bond_mode")),
		BondSlaves:  r.Form["bond_slaves"],
		VlanParent:  strings.TrimSpace(r.FormValue("vlan_parent")),
		VlanID:      vlanID,
		Comment:     strings.TrimSpace(r.FormValue("comment")),
	}
	if _, err := s.sys.SaveNetworkConfig(cfg, applyNow); err != nil {
		s.setHXTrigger(w, "Network configuration error: "+err.Error(), "error")
	} else {
		msg := fmt.Sprintf("Network interface '%s' configured (%s)", cfg.Name, cfg.Mode)
		s.recordEvent(msg, "success", "nasRefresh")
		s.setHXTrigger(w, msg, "success", "nasRefresh")
	}
	s.handleUIPartialNetwork(w, r)
}

func (s *Server) handleUIActionDeleteNetworkConfig(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = strings.TrimSpace(r.FormValue("name"))
	}
	if s.sys == nil {
		s.setHXTrigger(w, "System collector not initialized", "error")
		s.handleUIPartialNetwork(w, r)
		return
	}
	if _, err := s.sys.DeleteNetworkConfig(name, true); err != nil {
		s.setHXTrigger(w, "Failed removing network config: "+err.Error(), "error")
	} else {
		s.setHXTrigger(w, fmt.Sprintf("Removed managed config for '%s'", name), "info", "nasRefresh")
	}
	s.handleUIPartialNetwork(w, r)
}

// ---------------- 4. ZFS Replication (zfs send | zfs receive) ----------------

func (s *Server) handleListReplicationTasks(w http.ResponseWriter, r *http.Request) {
	if s.zfs == nil {
		s.errorResponse(w, http.StatusInternalServerError, "ZFS manager not initialized")
		return
	}
	s.jsonResponse(w, http.StatusOK, s.zfs.ListReplicationTasks())
}

func (s *Server) handleSaveReplicationTask(w http.ResponseWriter, r *http.Request) {
	if s.zfs == nil {
		s.errorResponse(w, http.StatusInternalServerError, "ZFS manager not initialized")
		return
	}
	var req zfs.ReplicationTask
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	saved, err := s.zfs.SaveReplicationTask(&req)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, saved)
}

func (s *Server) handleDeleteReplicationTask(w http.ResponseWriter, r *http.Request) {
	if s.zfs == nil {
		s.errorResponse(w, http.StatusInternalServerError, "ZFS manager not initialized")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if err := s.zfs.DeleteReplicationTask(id); err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})
}

func (s *Server) handleRunReplicationTask(w http.ResponseWriter, r *http.Request) {
	if s.zfs == nil {
		s.errorResponse(w, http.StatusInternalServerError, "ZFS manager not initialized")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	if err := s.zfs.RunReplicationTask(id); err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]string{"status": "started", "id": id})
}

func (s *Server) handleToggleReplicationTask(w http.ResponseWriter, r *http.Request) {
	if s.zfs == nil {
		s.errorResponse(w, http.StatusInternalServerError, "ZFS manager not initialized")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	t, err := s.zfs.ToggleReplicationTask(id)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, t)
}

func (s *Server) handleGetReplicationSSHKey(w http.ResponseWriter, r *http.Request) {
	if s.zfs == nil {
		s.errorResponse(w, http.StatusInternalServerError, "ZFS manager not initialized")
		return
	}
	pub, err := s.zfs.GetOrGenerateReplicationSSHKey()
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]string{"public_key": pub})
}

func (s *Server) handleUIPartialReplicationTasks(w http.ResponseWriter, r *http.Request) {
	s.renderUIPartial(w, "partials/replication_tasks.html", s.buildPartialViewData(viewFetchMask{
		replicationTasks: true, datasets: true,
	}))
}

func (s *Server) handleUIActionSaveReplicationTask(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	parseB := func(k string) bool {
		vals, ok := r.Form[k]
		if !ok || len(vals) == 0 {
			return false
		}
		v := strings.ToLower(strings.TrimSpace(vals[len(vals)-1]))
		return v == "true" || v == "on" || v == "1"
	}
	sshPort, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("ssh_port")))
	task := &zfs.ReplicationTask{
		ID:            strings.TrimSpace(r.FormValue("id")),
		Name:          strings.TrimSpace(r.FormValue("name")),
		SourceDataset: strings.TrimSpace(r.FormValue("source_dataset")),
		TargetDataset: strings.TrimSpace(r.FormValue("target_dataset")),
		Transport:     strings.TrimSpace(r.FormValue("transport")),
		SSHHost:       strings.TrimSpace(r.FormValue("ssh_host")),
		SSHPort:       sshPort,
		SSHUser:       strings.TrimSpace(r.FormValue("ssh_user")),
		Recursive:     parseB("recursive"),
		Compressed:    parseB("compressed"),
		RawSend:       parseB("raw_send"),
		Schedule:      strings.TrimSpace(r.FormValue("schedule")),
		FrequencyText: strings.TrimSpace(r.FormValue("frequency_text")),
		Enabled:       parseB("enabled"),
	}
	saved, err := s.zfs.SaveReplicationTask(task)
	if err != nil {
		s.setHXTrigger(w, "Replication task error: "+err.Error(), "error")
	} else {
		msg := fmt.Sprintf("ZFS Replication task '%s' saved", saved.Name)
		s.recordEvent(msg, "success", "replicationUpdate")
		s.setHXTrigger(w, msg, "success", "replicationUpdate")
	}
	s.handleUIPartialReplicationTasks(w, r)
}

func (s *Server) handleUIActionToggleReplicationTask(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.FormValue("id"))
	}
	if t, err := s.zfs.ToggleReplicationTask(id); err != nil {
		s.setHXTrigger(w, "Error toggling replication task: "+err.Error(), "error")
	} else {
		st := "disabled"
		if t.Enabled {
			st = "enabled"
		}
		s.setHXTrigger(w, fmt.Sprintf("Replication task '%s' %s", t.Name, st), "info", "replicationUpdate")
	}
	s.handleUIPartialReplicationTasks(w, r)
}

func (s *Server) handleUIActionRunReplicationTask(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.FormValue("id"))
	}
	if err := s.zfs.RunReplicationTask(id); err != nil {
		s.setHXTrigger(w, "Failed starting replication: "+err.Error(), "error")
	} else {
		s.setHXTrigger(w, "ZFS Replication started", "success", "replicationUpdate", "refreshNotifications")
	}
	s.handleUIPartialReplicationTasks(w, r)
}

func (s *Server) handleUIActionDeleteReplicationTask(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		id = strings.TrimSpace(r.FormValue("id"))
	}
	if err := s.zfs.DeleteReplicationTask(id); err != nil {
		s.setHXTrigger(w, "Failed deleting replication task: "+err.Error(), "error")
	} else {
		s.setHXTrigger(w, "ZFS Replication task deleted", "info", "replicationUpdate")
	}
	s.handleUIPartialReplicationTasks(w, r)
}

// ---------------- 5. HTTPS / TLS Configuration ----------------

func (s *Server) configSavePath() string {
	if p := strings.TrimSpace(os.Getenv("NAS_CONFIG_PATH")); p != "" {
		return p
	}
	if s.cfg != nil && s.cfg.MockMode {
		return ""
	}
	return "/etc/nas/config.json"
}

func (s *Server) handleGetTLSConfig(w http.ResponseWriter, r *http.Request) {
	s.jsonResponse(w, http.StatusOK, system.BuildTLSStatus(s.cfg))
}

func (s *Server) handleSaveTLSConfig(w http.ResponseWriter, r *http.Request) {
	if s.cfg == nil {
		s.errorResponse(w, http.StatusInternalServerError, "Config not initialized")
		return
	}
	var req struct {
		Enabled      bool   `json:"enabled"`
		HTTPSPort    int    `json:"https_port"`
		RedirectHTTP bool   `json:"redirect_http"`
		Action       string `json:"action"` // "", "generate_self_signed", "upload_custom"
		CertPEM      string `json:"cert_pem"`
		KeyPEM       string `json:"key_pem"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	if req.HTTPSPort <= 0 {
		req.HTTPSPort = 8443
	}
	if req.HTTPSPort < 1 || req.HTTPSPort > 65535 {
		s.errorResponse(w, http.StatusBadRequest, "HTTPS port must be between 1 and 65535")
		return
	}

	certPath := s.cfg.TLSCertPath
	if certPath == "" {
		certPath = system.DefaultTLSCertPath
	}
	keyPath := s.cfg.TLSKeyPath
	if keyPath == "" {
		keyPath = system.DefaultTLSKeyPath
	}

	if req.Action == "upload_custom" || (strings.TrimSpace(req.CertPEM) != "" && strings.TrimSpace(req.KeyPEM) != "") {
		if err := system.SaveCustomTLSCert([]byte(req.CertPEM), []byte(req.KeyPEM), certPath, keyPath); err != nil {
			s.errorResponse(w, http.StatusBadRequest, err.Error())
			return
		}
	} else if req.Action == "generate_self_signed" || (req.Enabled && !s.cfg.MockMode) {
		if req.Action == "generate_self_signed" {
			if err := system.GenerateSelfSignedCert(certPath, keyPath, nil); err != nil {
				s.errorResponse(w, http.StatusInternalServerError, err.Error())
				return
			}
		} else if _, err := os.Stat(certPath); os.IsNotExist(err) {
			if err := system.GenerateSelfSignedCert(certPath, keyPath, nil); err != nil {
				s.errorResponse(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	}

	s.cfg.TLSEnabled = req.Enabled
	s.cfg.HTTPSPort = req.HTTPSPort
	s.cfg.RedirectHTTP = req.RedirectHTTP
	s.cfg.TLSCertPath = certPath
	s.cfg.TLSKeyPath = keyPath

	if !s.cfg.MockMode && runtime.GOOS == "linux" {
		if sp := s.configSavePath(); sp != "" {
			if err := config.SaveConfig(sp, s.cfg); err != nil {
				s.errorResponse(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
	}

	s.jsonResponse(w, http.StatusOK, system.BuildTLSStatus(s.cfg))
}

func (s *Server) handleUIPartialTLSSettings(w http.ResponseWriter, r *http.Request) {
	s.renderUIPartial(w, "partials/tls_settings.html", s.buildPartialViewData(viewFetchMask{}))
}

func (s *Server) handleUIActionSaveTLS(w http.ResponseWriter, r *http.Request) {
	if s.cfg == nil {
		s.setHXTrigger(w, "Config not initialized", "error")
		s.handleUIPartialTLSSettings(w, r)
		return
	}
	_ = r.ParseForm()
	parseB := func(k string) bool {
		vals, ok := r.Form[k]
		if !ok || len(vals) == 0 {
			return false
		}
		v := strings.ToLower(strings.TrimSpace(vals[len(vals)-1]))
		return v == "true" || v == "on" || v == "1"
	}

	action := strings.TrimSpace(r.FormValue("tls_action"))
	enabled := parseB("tls_enabled")
	redirectHTTP := parseB("redirect_http")
	httpsPort, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("https_port")))
	if httpsPort <= 0 {
		httpsPort = 8443
	}
	if httpsPort < 1 || httpsPort > 65535 {
		s.setHXTrigger(w, "HTTPS port must be between 1 and 65535", "error")
		s.handleUIPartialTLSSettings(w, r)
		return
	}

	certPath := s.cfg.TLSCertPath
	if certPath == "" {
		certPath = system.DefaultTLSCertPath
	}
	keyPath := s.cfg.TLSKeyPath
	if keyPath == "" {
		keyPath = system.DefaultTLSKeyPath
	}
	if s.cfg.MockMode || runtime.GOOS != "linux" {
		if action == "generate_self_signed" {
			s.setHXTrigger(w, "Generated new self-signed ECDSA TLS certificate (Mock Mode)", "success", "tlsUpdate")
		} else {
			s.cfg.TLSEnabled = enabled
			s.cfg.HTTPSPort = httpsPort
			s.cfg.RedirectHTTP = redirectHTTP
			s.setHXTrigger(w, fmt.Sprintf("HTTPS / TLS settings saved (Enabled=%v, Port=%d)", enabled, httpsPort), "success", "tlsUpdate")
		}
		s.handleUIPartialTLSSettings(w, r)
		return
	}

	if action == "generate_self_signed" {
		if err := system.GenerateSelfSignedCert(certPath, keyPath, nil); err != nil {
			s.setHXTrigger(w, "Failed generating certificate: "+err.Error(), "error")
			s.handleUIPartialTLSSettings(w, r)
			return
		}
		s.cfg.TLSCertPath = certPath
		s.cfg.TLSKeyPath = keyPath
		s.setHXTrigger(w, "New 10-year self-signed ECDSA certificate generated! Restart nasd to apply.", "success", "tlsUpdate")
		s.handleUIPartialTLSSettings(w, r)
		return
	}

	certPEM := strings.TrimSpace(r.FormValue("cert_pem"))
	keyPEM := strings.TrimSpace(r.FormValue("key_pem"))
	if certPEM != "" || keyPEM != "" {
		if err := system.SaveCustomTLSCert([]byte(certPEM), []byte(keyPEM), certPath, keyPath); err != nil {
			s.setHXTrigger(w, "Certificate error: "+err.Error(), "error")
			s.handleUIPartialTLSSettings(w, r)
			return
		}
	} else if enabled {
		if _, err := os.Stat(certPath); os.IsNotExist(err) {
			if err := system.GenerateSelfSignedCert(certPath, keyPath, nil); err != nil {
				s.setHXTrigger(w, "Failed generating default certificate: "+err.Error(), "error")
				s.handleUIPartialTLSSettings(w, r)
				return
			}
		}
	}

	s.cfg.TLSEnabled = enabled
	s.cfg.HTTPSPort = httpsPort
	s.cfg.RedirectHTTP = redirectHTTP
	s.cfg.TLSCertPath = certPath
	s.cfg.TLSKeyPath = keyPath
	if sp := s.configSavePath(); sp != "" {
		if err := config.SaveConfig(sp, s.cfg); err != nil {
			s.setHXTrigger(w, "Failed saving config.json: "+err.Error(), "error")
			s.handleUIPartialTLSSettings(w, r)
			return
		}
	}

	msg := fmt.Sprintf("HTTPS / TLS config saved (Port %d) — restart nasd service to bind TLS listener.", httpsPort)
	s.recordEvent(msg, "success", "tlsUpdate")
	s.setHXTrigger(w, msg, "success", "tlsUpdate")

	if action == "save_and_restart" {
		go func() {
			time.Sleep(400 * time.Millisecond)
			_ = exec.Command("systemctl", "restart", "nasd.service").Run()
		}()
	}
	s.handleUIPartialTLSSettings(w, r)
}

// ---------------- 6. 1-Click Configuration Backup & Restore ----------------

func (s *Server) handleExportConfigBackup(w http.ResponseWriter, r *http.Request) {
	mockMode := s.cfg == nil || s.cfg.MockMode
	archive, filename, err := system.CreateConfigBackupArchive(mockMode)
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(archive)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func (s *Server) handleRestoreConfigBackup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "Invalid multipart upload: "+err.Error())
		return
	}
	file, _, err := r.FormFile("backup_file")
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, "backup_file upload is required")
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (16<<20)+1))
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	mockMode := s.cfg == nil || s.cfg.MockMode
	restored, err := system.ValidateAndExtractConfigBackup(raw, mockMode)
	if err != nil {
		s.errorResponse(w, http.StatusBadRequest, err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, map[string]any{
		"status":         "restored",
		"restored_count": len(restored),
		"restored_files": restored,
	})
}

func (s *Server) handleUIActionRestoreConfigBackup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		s.setHXTrigger(w, "Invalid backup upload: "+err.Error(), "error")
		s.renderUIPartial(w, "partials/config_backup.html", s.buildPartialViewData(viewFetchMask{}))
		return
	}
	file, _, err := r.FormFile("backup_file")
	if err != nil {
		s.setHXTrigger(w, "Please select a .tar.gz backup archive first", "error")
		s.renderUIPartial(w, "partials/config_backup.html", s.buildPartialViewData(viewFetchMask{}))
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (16<<20)+1))
	if err != nil {
		s.setHXTrigger(w, "Failed reading backup file: "+err.Error(), "error")
		s.renderUIPartial(w, "partials/config_backup.html", s.buildPartialViewData(viewFetchMask{}))
		return
	}
	mockMode := s.cfg == nil || s.cfg.MockMode
	restored, err := system.ValidateAndExtractConfigBackup(raw, mockMode)
	if err != nil {
		s.setHXTrigger(w, "Restore rejected: "+err.Error(), "error")
	} else {
		msg := fmt.Sprintf("Restored %d configuration file(s). Restart nasd / services to activate all settings.", len(restored))
		s.recordEvent(msg, "success", "nasRefresh")
		s.setHXTrigger(w, msg, "success", "nasRefresh")
	}
	s.renderUIPartial(w, "partials/config_backup.html", s.buildPartialViewData(viewFetchMask{}))
}
