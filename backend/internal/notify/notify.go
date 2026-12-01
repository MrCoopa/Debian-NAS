package notify

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EventKey identifies a specific NAS event type that can trigger notifications.
type EventKey string

const (
	EventZfsPoolDegraded    EventKey = "zfs_pool_degraded"
	EventZfsPoolErrors      EventKey = "zfs_pool_errors"
	EventZfsPoolCapacity    EventKey = "zfs_pool_capacity"
	EventZfsScrubCompleted  EventKey = "zfs_scrub_completed"
	EventDiskSmartFailure   EventKey = "disk_smart_failure"
	EventDiskOverheating    EventKey = "disk_overheating"
	EventDiskSmartTestDone  EventKey = "disk_smart_test_done"
	EventCloudSyncFailed    EventKey = "cloudsync_failed"
	EventCloudSyncCompleted EventKey = "cloudsync_completed"
	EventSnapshotFailed     EventKey = "snapshot_failed"
	EventSnapshotCompleted  EventKey = "snapshot_completed"
	EventSystemOverload     EventKey = "system_overload"
	EventAuthLoginFailed    EventKey = "auth_login_failed"
	EventSystemStartup      EventKey = "system_startup"
	EventUpdateAvailable    EventKey = "update_available"
)

// EmailConfig holds SMTP channel configuration.
type EmailConfig struct {
	Enabled     bool   `json:"enabled"`
	SMTPHost    string `json:"smtp_host"`
	SMTPPort    int    `json:"smtp_port"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	FromAddress string `json:"from_address"`
	ToAddress   string `json:"to_address"`
	UseTLS      bool   `json:"use_tls"`
}

// PushoverConfig holds Pushover channel configuration.
type PushoverConfig struct {
	Enabled  bool   `json:"enabled"`
	UserKey  string `json:"user_key"`
	AppToken string `json:"app_token"`
	Device   string `json:"device"`
	Priority int    `json:"priority"` // 0 = Normal, 1 = High (or auto-escalate on error)
	Sound    string `json:"sound"`
}

// EventSubscriptions controls which NAS events send notifications.
type EventSubscriptions struct {
	ZfsPoolDegraded    bool `json:"zfs_pool_degraded"`
	ZfsPoolErrors      bool `json:"zfs_pool_errors"`
	ZfsPoolCapacity    bool `json:"zfs_pool_capacity"`
	ZfsScrubCompleted  bool `json:"zfs_scrub_completed"`
	DiskSmartFailure   bool `json:"disk_smart_failure"`
	DiskOverheating    bool `json:"disk_overheating"`
	DiskSmartTestDone  bool `json:"disk_smart_test_done"`
	CloudSyncFailed    bool `json:"cloudsync_failed"`
	CloudSyncCompleted bool `json:"cloudsync_completed"`
	SnapshotFailed     bool `json:"snapshot_failed"`
	SnapshotCompleted  bool `json:"snapshot_completed"`
	SystemOverload     bool `json:"system_overload"`
	AuthLoginFailed    bool `json:"auth_login_failed"`
	SystemStartup      bool `json:"system_startup"`
	UpdateAvailable    bool `json:"update_available"`
}

// Config combines channels, event subscriptions, and anti-spam cooldown settings.
type Config struct {
	Email           EmailConfig        `json:"email"`
	Pushover        PushoverConfig     `json:"pushover"`
	Events          EventSubscriptions `json:"events"`
	CooldownMinutes int                `json:"cooldown_minutes"`
}

// DeliveryLog records a recent notification delivery attempt.
type DeliveryLog struct {
	Timestamp string `json:"timestamp"`
	Channel   string `json:"channel"`
	Event     string `json:"event"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	Severity  string `json:"severity"` // "error", "warning", "success", "info"
	Status    string `json:"status"`   // "SENT", "FAILED"
	Detail    string `json:"detail"`
}

// DefaultConfig returns sensible default notification settings.
func DefaultConfig() Config {
	return Config{
		Email: EmailConfig{
			Enabled:  false,
			SMTPPort: 587,
			UseTLS:   true,
		},
		Pushover: PushoverConfig{
			Enabled:  false,
			Priority: 0,
			Sound:    "pushover",
		},
		Events: EventSubscriptions{
			ZfsPoolDegraded:    true,
			ZfsPoolErrors:      true,
			ZfsPoolCapacity:    true,
			ZfsScrubCompleted:  true,
			DiskSmartFailure:   true,
			DiskOverheating:    true,
			DiskSmartTestDone:  false,
			CloudSyncFailed:    true,
			CloudSyncCompleted: true,
			SnapshotFailed:     true,
			SnapshotCompleted:  false,
			SystemOverload:     true,
			AuthLoginFailed:    true,
			SystemStartup:      true,
			UpdateAvailable:    true,
		},
		CooldownMinutes: 360, // 6 hours default cooldown for persistent state alerts
	}
}

// Manager dispatches notifications to Email and Pushover with state-based cooldown deduplication.
type Manager struct {
	mu          sync.RWMutex
	mockMode    bool
	configPath  string
	cfg         Config
	lastSent    map[string]time.Time
	history     []DeliveryLog
	httpClient  *http.Client
	sendEmailFn func(cfg EmailConfig, subject, body string) error
	sendPushFn  func(cfg PushoverConfig, title, message, severity string) error
}

// NewManager creates and loads a notification manager.
func NewManager(mockMode bool, configPath string) *Manager {
	if configPath == "" && !mockMode {
		configPath = "/etc/nas/notifications.json"
	}
	m := &Manager{
		mockMode:   mockMode,
		configPath: configPath,
		cfg:        DefaultConfig(),
		lastSent:   make(map[string]time.Time),
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
	m.sendEmailFn = m.sendEmailSMTP
	m.sendPushFn = m.sendPushoverHTTP

	if !mockMode && configPath != "" {
		m.loadConfigLocked()
	}
	return m
}

func (m *Manager) loadConfigLocked() {
	if m.configPath == "" {
		return
	}
	data, err := os.ReadFile(m.configPath)
	if err != nil {
		return
	}
	loaded := DefaultConfig()
	if err := json.Unmarshal(data, &loaded); err == nil {
		if loaded.Email.SMTPPort <= 0 {
			loaded.Email.SMTPPort = 587
		}
		if loaded.CooldownMinutes <= 0 {
			loaded.CooldownMinutes = 360
		}
		if loaded.Pushover.Sound == "" {
			loaded.Pushover.Sound = "pushover"
		}
		m.cfg = loaded
	}
}

func (m *Manager) saveConfigLocked() error {
	if m.mockMode && m.configPath == "" {
		return nil
	}
	if m.configPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.configPath), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := m.configPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmpPath, m.configPath)
}

// GetConfig returns a copy of the current configuration (with secrets intact for internal use).
func (m *Manager) GetConfig() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// GetSafeConfig returns a copy of the configuration with passwords/tokens masked for JSON API responses.
func (m *Manager) GetSafeConfig() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := m.cfg
	if cp.Email.Password != "" {
		cp.Email.Password = ""
	}
	if cp.Pushover.AppToken != "" {
		cp.Pushover.AppToken = ""
	}
	return cp
}

// HasEmailPassword reports whether an SMTP password is stored.
func (m *Manager) HasEmailPassword() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Email.Password != ""
}

// HasPushoverToken reports whether a Pushover App Token is stored.
func (m *Manager) HasPushoverToken() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Pushover.AppToken != ""
}

// SaveConfig updates the notification settings, preserving existing secrets when blank.
func (m *Manager) SaveConfig(next Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	next.Email.SMTPHost = strings.TrimSpace(next.Email.SMTPHost)
	next.Email.Username = strings.TrimSpace(next.Email.Username)
	next.Email.FromAddress = strings.TrimSpace(next.Email.FromAddress)
	next.Email.ToAddress = strings.TrimSpace(next.Email.ToAddress)
	next.Pushover.UserKey = strings.TrimSpace(next.Pushover.UserKey)
	next.Pushover.AppToken = strings.TrimSpace(next.Pushover.AppToken)
	next.Pushover.Device = strings.TrimSpace(next.Pushover.Device)
	next.Pushover.Sound = strings.ToLower(strings.TrimSpace(next.Pushover.Sound))

	if next.Email.Password == "" && m.cfg.Email.Password != "" {
		next.Email.Password = m.cfg.Email.Password
	}
	if next.Pushover.AppToken == "" && m.cfg.Pushover.AppToken != "" {
		next.Pushover.AppToken = m.cfg.Pushover.AppToken
	}
	if next.Email.SMTPPort <= 0 {
		next.Email.SMTPPort = 587
	}
	if next.CooldownMinutes <= 0 {
		next.CooldownMinutes = 360
	}
	if next.Pushover.Sound == "" {
		next.Pushover.Sound = "pushover"
	}

	m.cfg = next
	return m.saveConfigLocked()
}

// GetHistory returns a copy of the recent notification delivery logs (newest first).
func (m *Manager) GetHistory() []DeliveryLog {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]DeliveryLog, len(m.history))
	copy(out, m.history)
	return out
}

// ClearHistory clears the notification delivery log history.
func (m *Manager) ClearHistory() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.history = nil
}

// ClearDedupKey removes a state deduplication key once the underlying condition resolves.
func (m *Manager) ClearDedupKey(dedupKey string) {
	if dedupKey == "" {
		return
	}
	m.mu.Lock()
	delete(m.lastSent, dedupKey)
	m.mu.Unlock()
}

// IsEventEnabled checks whether the given EventKey is enabled in EventSubscriptions.
func (c Config) IsEventEnabled(key EventKey) bool {
	switch key {
	case EventZfsPoolDegraded:
		return c.Events.ZfsPoolDegraded
	case EventZfsPoolErrors:
		return c.Events.ZfsPoolErrors
	case EventZfsPoolCapacity:
		return c.Events.ZfsPoolCapacity
	case EventZfsScrubCompleted:
		return c.Events.ZfsScrubCompleted
	case EventDiskSmartFailure:
		return c.Events.DiskSmartFailure
	case EventDiskOverheating:
		return c.Events.DiskOverheating
	case EventDiskSmartTestDone:
		return c.Events.DiskSmartTestDone
	case EventCloudSyncFailed:
		return c.Events.CloudSyncFailed
	case EventCloudSyncCompleted:
		return c.Events.CloudSyncCompleted
	case EventSnapshotFailed:
		return c.Events.SnapshotFailed
	case EventSnapshotCompleted:
		return c.Events.SnapshotCompleted
	case EventSystemOverload:
		return c.Events.SystemOverload
	case EventAuthLoginFailed:
		return c.Events.AuthLoginFailed
	case EventSystemStartup:
		return c.Events.SystemStartup
	case EventUpdateAvailable:
		return c.Events.UpdateAvailable
	default:
		return false
	}
}

// Notify checks whether eventKey is enabled and not in cooldown for dedupKey,
// then dispatches the notification to all enabled channels (Email, Pushover).
func (m *Manager) Notify(eventKey EventKey, dedupKey, title, message, severity string) {
	m.mu.Lock()
	cfg := m.cfg
	if !cfg.IsEventEnabled(eventKey) {
		m.mu.Unlock()
		return
	}
	if !cfg.Email.Enabled && !cfg.Pushover.Enabled {
		m.mu.Unlock()
		return
	}
	now := time.Now()
	if dedupKey != "" {
		cooldown := time.Duration(cfg.CooldownMinutes) * time.Minute
		if cooldown <= 0 {
			cooldown = 6 * time.Hour
		}
		for k, ts := range m.lastSent {
			if now.Sub(ts) >= cooldown {
				delete(m.lastSent, k)
			}
		}
		if last, ok := m.lastSent[dedupKey]; ok && now.Sub(last) < cooldown {
			m.mu.Unlock()
			return
		}
		m.lastSent[dedupKey] = now
	}
	m.mu.Unlock()

	runDispatch := func() {
		if !m.dispatch(cfg, string(eventKey), title, message, severity) && dedupKey != "" {
			// All enabled channels failed — roll back cooldown so a transient outage does not silence alerts for hours!
			m.mu.Lock()
			if ts, ok := m.lastSent[dedupKey]; ok && ts.Equal(now) {
				delete(m.lastSent, dedupKey)
			}
			m.mu.Unlock()
		}
	}

	if m.mockMode {
		runDispatch()
	} else {
		go runDispatch()
	}
}

func (m *Manager) dispatch(cfg Config, eventLabel, title, message, severity string) bool {
	deliveredAny := false
	if cfg.Email.Enabled {
		err := m.sendEmail(cfg.Email, title, message, severity)
		m.recordDelivery("Email", eventLabel, title, message, severity, err)
		if err == nil {
			deliveredAny = true
		}
	}
	if cfg.Pushover.Enabled {
		err := m.sendPushover(cfg.Pushover, title, message, severity)
		m.recordDelivery("Pushover", eventLabel, title, message, severity, err)
		if err == nil {
			deliveredAny = true
		}
	}
	return deliveredAny
}

func (m *Manager) recordDelivery(channel, eventLabel, title, message, severity string, err error) {
	status := "SENT"
	detail := "Delivered successfully"
	if err != nil {
		status = "FAILED"
		detail = err.Error()
	}
	entry := DeliveryLog{
		Timestamp: time.Now().Format("2006-01-02 15:04:05"),
		Channel:   channel,
		Event:     eventLabel,
		Title:     title,
		Message:   message,
		Severity:  severity,
		Status:    status,
		Detail:    detail,
	}
	m.mu.Lock()
	m.history = append([]DeliveryLog{entry}, m.history...)
	if len(m.history) > 30 {
		m.history = m.history[:30]
	}
	m.mu.Unlock()
}

// SendTestChannel sends an immediate test message over the specified channel ("email" or "pushover").
func (m *Manager) SendTestChannel(channel string) error {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	return m.sendTestWithConfig(channel, cfg)
}

// SendTestChannelWithConfig tests a channel using transient form settings without persisting them.
// Empty secrets fall back to the currently saved credentials.
func (m *Manager) SendTestChannelWithConfig(channel string, override Config) error {
	m.mu.RLock()
	saved := m.cfg
	m.mu.RUnlock()

	if override.Email.Password == "" {
		override.Email.Password = saved.Email.Password
	}
	if override.Pushover.AppToken == "" {
		override.Pushover.AppToken = saved.Pushover.AppToken
	}
	return m.sendTestWithConfig(channel, override)
}

func (m *Manager) sendTestWithConfig(channel string, cfg Config) error {
	title := "DebianNAS Test Notification"
	msg := fmt.Sprintf("This is a test notification from your DebianNAS appliance (%s).", time.Now().Format("2006-01-02 15:04:05"))

	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "email":
		err := m.sendEmail(cfg.Email, title, msg, "info")
		m.recordDelivery("Email", "test_notification", title, msg, "info", err)
		return err
	case "pushover":
		err := m.sendPushover(cfg.Pushover, title, msg, "info")
		m.recordDelivery("Pushover", "test_notification", title, msg, "info", err)
		return err
	default:
		return fmt.Errorf("unknown notification channel '%s'", channel)
	}
}

func (m *Manager) sendEmail(cfg EmailConfig, title, message, severity string) error {
	if strings.TrimSpace(cfg.SMTPHost) == "" {
		return fmt.Errorf("SMTP host is required")
	}
	if strings.TrimSpace(cfg.ToAddress) == "" {
		return fmt.Errorf("recipient email address (To) is required")
	}
	if cfg.FromAddress == "" {
		cfg.FromAddress = cfg.Username
	}
	if cfg.FromAddress == "" {
		cfg.FromAddress = "debian-nas@localhost"
	}
	if cfg.SMTPPort <= 0 {
		cfg.SMTPPort = 587
	}
	if m.mockMode && m.sendEmailFn == nil {
		return nil
	}
	if m.sendEmailFn != nil {
		if m.mockMode {
			return nil
		}
		return m.sendEmailFn(cfg, fmt.Sprintf("[DebianNAS] [%s] %s", strings.ToUpper(severity), title), message)
	}
	return nil
}

func (m *Manager) sendPushover(cfg PushoverConfig, title, message, severity string) error {
	if strings.TrimSpace(cfg.UserKey) == "" {
		return fmt.Errorf("Pushover User Key is required")
	}
	if strings.TrimSpace(cfg.AppToken) == "" {
		return fmt.Errorf("Pushover Application API Token is required")
	}
	if m.mockMode {
		return nil
	}
	if m.sendPushFn != nil {
		return m.sendPushFn(cfg, title, message, severity)
	}
	return nil
}

func stripHeaderCRLF(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(s))
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-3]) + "..."
}

func buildEmailMessage(cfg EmailConfig, subject, body string) (envelopeFrom string, recipients []string, rawMsg string, err error) {
	fromRaw := stripHeaderCRLF(cfg.FromAddress)
	if fromRaw == "" {
		fromRaw = stripHeaderCRLF(cfg.Username)
	}
	if fromRaw == "" {
		fromRaw = "debian-nas@localhost"
	}
	var fromHeader string
	if parsed, parseErr := mail.ParseAddress(fromRaw); parseErr == nil && parsed.Address != "" {
		envelopeFrom = parsed.Address
		if parsed.Name != "" {
			fromHeader = parsed.String()
		} else {
			fromHeader = (&mail.Address{Name: "DebianNAS", Address: parsed.Address}).String()
		}
	} else {
		if strings.ContainsAny(fromRaw, " \t<>") {
			return "", nil, "", fmt.Errorf("invalid From email address '%s'", fromRaw)
		}
		envelopeFrom = fromRaw
		fromHeader = fmt.Sprintf("DebianNAS <%s>", fromRaw)
	}

	for _, r := range strings.Split(cfg.ToAddress, ",") {
		r = stripHeaderCRLF(r)
		if r == "" {
			continue
		}
		if parsed, parseErr := mail.ParseAddress(r); parseErr == nil && parsed.Address != "" {
			recipients = append(recipients, parsed.Address)
		} else if !strings.ContainsAny(r, " \t<>") && strings.Contains(r, "@") {
			recipients = append(recipients, r)
		} else {
			return "", nil, "", fmt.Errorf("invalid recipient email address '%s'", r)
		}
	}
	if len(recipients) == 0 {
		return "", nil, "", fmt.Errorf("no valid recipient email addresses")
	}

	cleanSubject := stripHeaderCRLF(subject)
	encodedSubject := mime.QEncoding.Encode("utf-8", cleanSubject)

	msg := strings.Builder{}
	msg.WriteString(fmt.Sprintf("From: %s\r\n", fromHeader))
	msg.WriteString(fmt.Sprintf("To: %s\r\n", strings.Join(recipients, ", ")))
	msg.WriteString(fmt.Sprintf("Subject: %s\r\n", encodedSubject))
	msg.WriteString(fmt.Sprintf("Date: %s\r\n", time.Now().Format(time.RFC1123Z)))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/plain; charset=UTF-8\r\n\r\n")
	msg.WriteString(body + "\r\n")
	return envelopeFrom, recipients, msg.String(), nil
}

func (m *Manager) sendEmailSMTP(cfg EmailConfig, subject, body string) error {
	host := strings.TrimSpace(cfg.SMTPHost)
	addr := net.JoinHostPort(host, strconv.Itoa(cfg.SMTPPort))

	envelopeFrom, recipients, rawMsg, err := buildEmailMessage(cfg, subject, body)
	if err != nil {
		return err
	}

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	tlsCfg := &tls.Config{ServerName: host}

	if cfg.SMTPPort == 465 {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("SMTP connection to %s failed: %w", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("SMTP handshake failed: %w", err)
	}
	defer client.Close()

	if cfg.UseTLS && cfg.SMTPPort != 465 {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return fmt.Errorf("SMTP server %s does not support STARTTLS (refusing plaintext fallback while UseTLS is enabled)", addr)
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("STARTTLS failed: %w", err)
		}
	}

	if cfg.Username != "" && cfg.Password != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP authentication failed: %w", err)
		}
	}

	if err := client.Mail(envelopeFrom); err != nil {
		return fmt.Errorf("SMTP MAIL FROM failed: %w", err)
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("SMTP RCPT TO (%s) failed: %w", rcpt, err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA failed: %w", err)
	}
	if _, err := w.Write([]byte(rawMsg)); err != nil {
		return fmt.Errorf("SMTP write failed: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP close failed: %w", err)
	}
	_ = client.Quit()
	return nil
}

func buildPushoverForm(cfg PushoverConfig, title, message, severity string) url.Values {
	priority := cfg.Priority
	if severity == "error" && priority < 1 {
		priority = 1 // Escalate critical errors to High Priority
	}
	if priority < -2 {
		priority = -2
	} else if priority > 2 {
		priority = 2
	}
	form := url.Values{
		"token":    {strings.TrimSpace(cfg.AppToken)},
		"user":     {strings.TrimSpace(cfg.UserKey)},
		"title":    {truncateRunes(fmt.Sprintf("[DebianNAS] %s", title), 250)},
		"message":  {truncateRunes(message, 1024)},
		"priority": {strconv.Itoa(priority)},
	}
	if priority == 2 {
		// Emergency priority requires retry (>=30s) and expire (<=10800s) parameters per Pushover API.
		form.Set("retry", "60")
		form.Set("expire", "3600")
	}
	if dev := strings.TrimSpace(cfg.Device); dev != "" {
		form.Set("device", dev)
	}
	if snd := strings.ToLower(strings.TrimSpace(cfg.Sound)); snd != "" {
		form.Set("sound", snd)
	}
	return form
}

func (m *Manager) sendPushoverHTTP(cfg PushoverConfig, title, message, severity string) error {
	form := buildPushoverForm(cfg, title, message, severity)

	httpClient := m.httpClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := httpClient.PostForm("https://api.pushover.net/1/messages.json", form)
	if err != nil {
		return fmt.Errorf("Pushover request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Pushover API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
