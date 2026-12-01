package notify

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNotifyManager_SavePreservesSecretsAndCooldownDedup(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "notifications.json")
	m := NewManager(true, cfgFile)

	cfg := DefaultConfig()
	cfg.Email.Enabled = true
	cfg.Email.SMTPHost = "smtp.example.com"
	cfg.Email.SMTPPort = 587
	cfg.Email.Username = "nas@example.com"
	cfg.Email.Password = "SecretSmtpPassword"
	cfg.Email.FromAddress = "nas@example.com"
	cfg.Email.ToAddress = "admin@example.com"

	cfg.Pushover.Enabled = true
	cfg.Pushover.UserKey = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
	cfg.Pushover.AppToken = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	cfg.CooldownMinutes = 60

	if err := m.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	if !m.HasEmailPassword() || !m.HasPushoverToken() {
		t.Fatalf("expected stored email password and pushover token")
	}

	// Updating without re-entering secrets must preserve them
	cfgUpdate := cfg
	cfgUpdate.Email.Password = ""
	cfgUpdate.Pushover.AppToken = ""
	cfgUpdate.Email.ToAddress = "ops@example.com"
	if err := m.SaveConfig(cfgUpdate); err != nil {
		t.Fatalf("SaveConfig update failed: %v", err)
	}
	full := m.GetConfig()
	if full.Email.Password != "SecretSmtpPassword" || full.Pushover.AppToken != "azGDORePK8gMaC0QOYAMyEEuzJnyUi" {
		t.Fatalf("expected blank secrets on update to preserve stored secrets, got email=%q pushover=%q", full.Email.Password, full.Pushover.AppToken)
	}
	safe := m.GetSafeConfig()
	if safe.Email.Password != "" || safe.Pushover.AppToken != "" {
		t.Fatalf("expected GetSafeConfig to mask secrets")
	}

	// Verify event dispatch + cooldown deduplication
	m.Notify(EventZfsPoolDegraded, "pool-health:DATA:DEGRADED", "Pool DATA is DEGRADED", "Disk sdb faulted", "error")
	hist := m.GetHistory()
	if len(hist) != 2 {
		t.Fatalf("expected 2 deliveries (Email + Pushover), got %d", len(hist))
	}

	// Second call with same dedupKey within cooldown must be suppressed
	m.Notify(EventZfsPoolDegraded, "pool-health:DATA:DEGRADED", "Pool DATA is DEGRADED", "Disk sdb faulted", "error")
	if len(m.GetHistory()) != 2 {
		t.Fatalf("expected duplicate alert within cooldown to be suppressed, got %d history items", len(m.GetHistory()))
	}

	// Clearing dedupKey when pool recovers allows immediate re-notification on future degradation
	m.ClearDedupKey("pool-health:DATA:DEGRADED")
	m.Notify(EventZfsPoolDegraded, "pool-health:DATA:DEGRADED", "Pool DATA is DEGRADED", "Disk sdb faulted again", "error")
	if len(m.GetHistory()) != 4 {
		t.Fatalf("expected alert after ClearDedupKey to dispatch, got %d history items", len(m.GetHistory()))
	}

	// Disabled event must not dispatch
	m.Notify(EventSnapshotCompleted, "", "Snapshot created", "DATA@auto", "success")
	if len(m.GetHistory()) != 4 {
		t.Fatalf("expected disabled event EventSnapshotCompleted not to dispatch")
	}

	// Test channels
	if err := m.SendTestChannel("email"); err != nil {
		t.Fatalf("SendTestChannel(email) failed: %v", err)
	}
	if err := m.SendTestChannel("pushover"); err != nil {
		t.Fatalf("SendTestChannel(pushover) failed: %v", err)
	}
}

func TestNotify_EmailHeaderSanitizationAndUTF8Subject(t *testing.T) {
	cfg := EmailConfig{
		FromAddress: "NAS Admin <nas@example.com>",
		ToAddress:   "Ops Team <ops@example.com>, second@example.com",
	}
	envFrom, rcpts, rawMsg, err := buildEmailMessage(cfg, "Überprüfung\r\nBcc: evil@attacker.com", "Line 1")
	if err != nil {
		t.Fatalf("buildEmailMessage failed: %v", err)
	}
	if envFrom != "nas@example.com" {
		t.Fatalf("expected bare envelopeFrom nas@example.com, got %q", envFrom)
	}
	if len(rcpts) != 2 || rcpts[0] != "ops@example.com" || rcpts[1] != "second@example.com" {
		t.Fatalf("unexpected recipients: %v", rcpts)
	}
	if strings.Contains(rawMsg, "\r\nBcc:") || strings.Contains(rawMsg, "\nBcc:") {
		t.Fatalf("header injection was not stripped:\n%s", rawMsg)
	}
	if !strings.Contains(rawMsg, "Subject: =?utf-8?") {
		t.Fatalf("expected Q-encoded UTF-8 subject, got:\n%s", rawMsg)
	}

	// Reject malformed recipient
	badCfg := cfg
	badCfg.ToAddress = "not an email address"
	if _, _, _, err := buildEmailMessage(badCfg, "Test", "Body"); err == nil {
		t.Fatalf("expected invalid recipient address to fail")
	}
}

func TestNotify_PushoverEmergencyPriorityAndRuneTruncation(t *testing.T) {
	longTitle := strings.Repeat("Ä", 300)
	longMsg := strings.Repeat("Ö", 1200)
	form := buildPushoverForm(PushoverConfig{
		AppToken: " tok ",
		UserKey:  " usr ",
		Priority: 2,
		Sound:    "Mechanical",
	}, longTitle, longMsg, "error")

	if form.Get("priority") != "2" || form.Get("retry") != "60" || form.Get("expire") != "3600" {
		t.Fatalf("expected priority 2 with retry=60 and expire=3600, got %+v", form)
	}
	if form.Get("sound") != "mechanical" {
		t.Fatalf("expected lowercased sound 'mechanical', got %q", form.Get("sound"))
	}
	if got := len([]rune(form.Get("title"))); got > 250 {
		t.Fatalf("expected title <= 250 runes, got %d", got)
	}
	if got := len([]rune(form.Get("message"))); got > 1024 {
		t.Fatalf("expected message <= 1024 runes, got %d", got)
	}
}

func TestNotify_FailedDeliveryRollsBackCooldown(t *testing.T) {
	cfgFile := filepath.Join(t.TempDir(), "notifications.json")
	m := NewManager(false, cfgFile)

	cfg := DefaultConfig()
	cfg.Email.Enabled = true
	cfg.Email.SMTPHost = "smtp.example.com"
	cfg.Email.SMTPPort = 587
	cfg.Email.FromAddress = "nas@example.com"
	cfg.Email.ToAddress = "admin@example.com"
	cfg.CooldownMinutes = 60
	if err := m.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}

	var attempts atomic.Int32
	done := make(chan struct{}, 4)
	m.sendEmailFn = func(cfg EmailConfig, subject, body string) error {
		n := attempts.Add(1)
		defer func() { done <- struct{}{} }()
		if n == 1 {
			return fmt.Errorf("temporary SMTP error")
		}
		return nil
	}

	// First attempt fails -> cooldown must be rolled back
	m.Notify(EventZfsPoolDegraded, "pool-health:DATA:DEGRADED", "Pool degraded", "Details", "error")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for first dispatch")
	}
	// Wait briefly for rollback lock acquisition after sendEmailFn returns
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.RLock()
		_, stillLocked := m.lastSent["pool-health:DATA:DEGRADED"]
		m.mu.RUnlock()
		if !stillLocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Immediate retry must NOT be suppressed by cooldown
	m.Notify(EventZfsPoolDegraded, "pool-health:DATA:DEGRADED", "Pool degraded", "Details", "error")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for retry dispatch after rollback")
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 2 attempts after cooldown rollback, got %d", got)
	}

	// Third call after successful delivery MUST be suppressed by cooldown
	m.Notify(EventZfsPoolDegraded, "pool-health:DATA:DEGRADED", "Pool degraded", "Details", "error")
	time.Sleep(50 * time.Millisecond)
	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected third call after successful delivery to be suppressed, got %d attempts", got)
	}
}

