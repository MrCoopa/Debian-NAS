package system

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

var allowedServiceUnits = map[string]bool{
	"smbd.service":              true,
	"nmbd.service":              true,
	"nfs-kernel-server.service": true,
	"wsdd.service":              true,
	"wsdd2.service":             true,
	"ssh.service":               true,
	"hd-idle.service":           true,
	"smartmontools.service":     true,
	"smartd.service":            true,
}

var allowedServiceActions = map[string]bool{
	"start":   true,
	"stop":    true,
	"restart": true,
	"reload":  true,
	"enable":  true,
	"disable": true,
}

func resolveControllableUnit(unit string) (string, error) {
	u := strings.TrimSpace(unit)
	if u == "zfs.target" {
		return "", fmt.Errorf("zfs.target is a core kernel target and cannot be stopped/restarted via UI")
	}
	if !allowedServiceUnits[u] {
		return "", fmt.Errorf("unsupported or disallowed service unit '%s'", unit)
	}
	if runtime.GOOS != "linux" {
		return u, nil
	}
	// Resolve wsdd vs wsdd2 and smartmontools vs smartd automatically on Debian 13
	if u == "wsdd.service" {
		for _, cand := range []string{"wsdd2.service", "wsdd.service", "wsdd-server.service"} {
			if out, err := exec.Command("systemctl", "cat", cand).CombinedOutput(); err == nil && len(out) > 0 {
				return cand, nil
			}
		}
	}
	if u == "smartmontools.service" {
		for _, cand := range []string{"smartmontools.service", "smartd.service"} {
			if out, err := exec.Command("systemctl", "cat", cand).CombinedOutput(); err == nil && len(out) > 0 {
				return cand, nil
			}
		}
	}
	return u, nil
}

// ControlService runs start/stop/restart/reload/enable/disable on an allowlisted systemd unit
// and refreshes the collector's service cache immediately.
func (c *Collector) ControlService(unit, action string) error {
	act := strings.ToLower(strings.TrimSpace(action))
	if !allowedServiceActions[act] {
		return fmt.Errorf("invalid service action '%s'", action)
	}
	resolvedUnit, err := resolveControllableUnit(unit)
	if err != nil {
		return err
	}

	if c.mockMode || runtime.GOOS != "linux" {
		c.mu.Lock()
		c.lastServicesCheck = time.Time{}
		for i := range c.servicesCache {
			if c.servicesCache[i].Unit == unit {
				if act == "stop" || act == "disable" {
					c.servicesCache[i].State = "inactive"
					c.servicesCache[i].StateLabel = "Inactive (stopped)"
					c.servicesCache[i].BadgeClass = "slate"
					c.servicesCache[i].Active = false
				} else {
					c.servicesCache[i].State = "active"
					c.servicesCache[i].StateLabel = "Active (running)"
					c.servicesCache[i].BadgeClass = "green"
					c.servicesCache[i].Active = true
				}
			}
		}
		c.mu.Unlock()
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, cmdErr := exec.CommandContext(ctx, "systemctl", act, resolvedUnit).CombinedOutput()
	if cmdErr != nil {
		return fmt.Errorf("systemctl %s %s failed: %v (%s)", act, resolvedUnit, cmdErr, strings.TrimSpace(string(out)))
	}

	// Keep nmbd synchronized when restarting/starting/stopping smbd
	if resolvedUnit == "smbd.service" && (act == "start" || act == "stop" || act == "restart" || act == "reload") {
		ctx2, cancel2 := context.WithTimeout(context.Background(), 8*time.Second)
		_ = exec.CommandContext(ctx2, "systemctl", act, "nmbd.service").Run()
		cancel2()
	}

	c.mu.Lock()
	c.lastServicesCheck = time.Time{}
	c.servicesCache = c.collectServices()
	c.lastServicesCheck = time.Now()
	if c.cachedStatus != nil {
		c.cachedStatus.Services = make([]ServiceStatus, len(c.servicesCache))
		copy(c.cachedStatus.Services, c.servicesCache)
	}
	c.mu.Unlock()
	return nil
}

// GetServiceLogs fetches recent journalctl entries for an allowlisted service unit.
func (c *Collector) GetServiceLogs(unit string, lines int) (string, string, error) {
	if lines <= 0 || lines > 500 {
		lines = 120
	}
	u := strings.TrimSpace(unit)
	if u != "zfs.target" && u != "nasd.service" {
		resolved, err := resolveControllableUnit(u)
		if err != nil {
			return "", "", err
		}
		u = resolved
	}

	if c.mockMode || runtime.GOOS != "linux" {
		now := time.Now().Format("2006-01-02T15:04:05")
		mockLog := fmt.Sprintf(
			"%s debian-nas systemd[1]: Started %s.\n"+
				"%s debian-nas %s: Listening and healthy (Mock Mode telemetry).\n"+
				"%s debian-nas %s: All client endpoints verified OK.\n",
			now, u, now, strings.TrimSuffix(u, ".service"), now, strings.TrimSuffix(u, ".service"),
		)
		return u, mockLog, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "journalctl", "-u", u, "-n", fmt.Sprintf("%d", lines), "--no-pager", "-o", "short-iso").CombinedOutput()
	if err != nil && len(out) == 0 {
		return u, "", fmt.Errorf("failed reading journalctl for %s: %v", u, err)
	}
	text := strings.TrimSpace(string(out))
	if text == "" {
		text = "(No journal entries found for " + u + ")"
	}
	return u, text, nil
}
