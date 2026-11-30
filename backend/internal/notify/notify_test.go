package notify

import (
	"path/filepath"
	"testing"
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
