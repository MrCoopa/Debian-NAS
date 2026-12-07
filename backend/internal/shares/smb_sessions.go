package shares

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SmbSession models an active Samba client session / share connection reported by smbstatus.
type SmbSession struct {
	PID             string   `json:"pid"`
	Username        string   `json:"username"`
	Group           string   `json:"group,omitempty"`
	Machine         string   `json:"machine"`
	IP              string   `json:"ip"`
	ProtocolVersion string   `json:"protocol_version"`
	Share           string   `json:"share"`
	ConnectedAt     string   `json:"connected_at,omitempty"`
	Encryption      string   `json:"encryption,omitempty"`
	Signing         string   `json:"signing,omitempty"`
	OpenFiles       []string `json:"open_files,omitempty"`
}

// smbstatus -j (Samba 4.16+) JSON structures (partial, resilient to minor version differences)
type smbStatusJSON struct {
	Sessions map[string]struct {
		SessionID       string `json:"session_id"`
		ServerID        struct {
			PID string `json:"pid"`
		} `json:"server_id"`
		Username        string `json:"username"`
		Groupname       string `json:"groupname"`
		RemoteMachine   string `json:"remote_machine"`
		Hostname        string `json:"hostname"`
		SessionDialect  string `json:"session_dialect"`
		Encryption      struct {
			Cipher string `json:"cipher"`
		} `json:"encryption"`
		Signing struct {
			Cipher string `json:"cipher"`
		} `json:"signing"`
	} `json:"sessions"`
	Tcons map[string]struct {
		Service     string `json:"service"`
		SessionID   string `json:"session_id"`
		ConnectedAt string `json:"connected_at"`
		Machine     string `json:"machine"`
		ServerID    struct {
			PID string `json:"pid"`
		} `json:"server_id"`
	} `json:"tcons"`
	OpenFiles map[string]struct {
		ServicePath string `json:"service_path"`
		Filename    string `json:"filename"`
		Opens       map[string]struct {
			ServerID struct {
				PID string `json:"pid"`
			} `json:"server_id"`
			AccessMask struct {
				Hex string `json:"hex"`
			} `json:"access_mask"`
		} `json:"opens"`
	} `json:"open_files"`
}

func parseSmbstatusJSON(raw []byte) ([]SmbSession, error) {
	var parsed smbStatusJSON
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}

	// Index tcons by session_id / pid
	tconsBySess := make(map[string][]string)
	connAtBySess := make(map[string]string)
	for _, tc := range parsed.Tcons {
		key := tc.SessionID
		if key == "" {
			key = tc.ServerID.PID
		}
		if tc.Service != "" && !strings.EqualFold(tc.Service, "IPC$") {
			tconsBySess[key] = append(tconsBySess[key], tc.Service)
		}
		if connAtBySess[key] == "" && tc.ConnectedAt != "" {
			connAtBySess[key] = tc.ConnectedAt
		}
	}

	// Index open files by pid
	filesByPID := make(map[string][]string)
	for pathKey, of := range parsed.OpenFiles {
		name := of.Filename
		if name == "" {
			name = pathKey
		}
		for _, op := range of.Opens {
			if op.ServerID.PID != "" && name != "" {
				filesByPID[op.ServerID.PID] = append(filesByPID[op.ServerID.PID], name)
			}
		}
	}

	var out []SmbSession
	for sid, sess := range parsed.Sessions {
		pid := strings.TrimSpace(sess.ServerID.PID)
		if pid == "" {
			continue
		}
		sharesList := tconsBySess[sid]
		if len(sharesList) == 0 {
			sharesList = tconsBySess[pid]
		}
		shareLabel := strings.Join(uniqueStrings(sharesList), ", ")
		if shareLabel == "" {
			shareLabel = "IPC$"
		}

		ip := sess.RemoteMachine
		if ip == "" {
			ip = sess.Hostname
		}
		machine := sess.Hostname
		if machine == "" {
			machine = ip
		}
		enc := sess.Encryption.Cipher
		if enc == "" || enc == "-" {
			enc = "none"
		}
		sig := sess.Signing.Cipher
		if sig == "" || sig == "-" {
			sig = "none"
		}
		connAt := connAtBySess[sid]
		if connAt == "" {
			connAt = connAtBySess[pid]
		}

		out = append(out, SmbSession{
			PID:             pid,
			Username:        sess.Username,
			Group:           sess.Groupname,
			Machine:         machine,
			IP:              ip,
			ProtocolVersion: sess.SessionDialect,
			Share:           shareLabel,
			ConnectedAt:     connAt,
			Encryption:      enc,
			Signing:         sig,
			OpenFiles:       uniqueStrings(filesByPID[pid]),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Username != out[j].Username {
			return out[i].Username < out[j].Username
		}
		return out[i].PID < out[j].PID
	})
	return out, nil
}

// parseSmbstatusText parses classic tabular output of `smbstatus -b` / `smbstatus -p`.
func parseSmbstatusText(raw string) []SmbSession {
	var out []SmbSession
	inRows := false
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "---") {
			inRows = true
			continue
		}
		if !inRows {
			continue
		}
		if strings.HasPrefix(line, "Service ") || strings.HasPrefix(line, "No locked files") {
			break
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		if _, err := strconv.Atoi(fields[0]); err != nil {
			continue
		}
		pid := fields[0]
		user := fields[1]
		grp := fields[2]
		machine := fields[3]
		proto := ""
		if len(fields) >= 6 {
			proto = fields[5]
		}
		out = append(out, SmbSession{
			PID:             pid,
			Username:        user,
			Group:           grp,
			Machine:         machine,
			IP:              strings.Trim(fields[4], "()"),
			ProtocolVersion: proto,
			Share:           "SMB",
		})
	}
	return out
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (m *Manager) ListSmbSessions() ([]SmbSession, error) {
	if m.mockMode || runtime.GOOS != "linux" {
		return []SmbSession{
			{
				PID:             "4218",
				Username:        "niklas",
				Group:           "nasusers",
				Machine:         "DESKTOP-WORKSTATION",
				IP:              "192.168.2.42",
				ProtocolVersion: "SMB3_11",
				Share:           "Niklas",
				ConnectedAt:     "09:12:04",
				Encryption:      "AES-128-GCM",
				Signing:         "AES-128-GMAC",
				OpenFiles:       []string{"Projects/Debian-NAS/build.log"},
			},
			{
				PID:             "4309",
				Username:        "scanner",
				Group:           "nasusers",
				Machine:         "KYOCERA-MFP",
				IP:              "192.168.2.50",
				ProtocolVersion: "SMB2_10",
				Share:           "Scans",
				ConnectedAt:     "09:44:18",
				Encryption:      "none",
				Signing:         "HMAC-SHA256",
			},
		}, nil
	}

	if out, err := m.execCmd(5*time.Second, "smbstatus", "-j"); err == nil && len(out) > 0 {
		if sessions, jErr := parseSmbstatusJSON(out); jErr == nil {
			return sessions, nil
		}
	}

	out, err := m.execCmd(5*time.Second, "smbstatus", "-b")
	if err != nil {
		return nil, fmt.Errorf("smbstatus failed: %v", err)
	}
	return parseSmbstatusText(string(out)), nil
}

// DisconnectSmbSession terminates an active smbd session PID after verifying it exists in smbstatus.
func (m *Manager) DisconnectSmbSession(pid string) error {
	cleanPID := strings.TrimSpace(pid)
	pidNum, err := strconv.Atoi(cleanPID)
	if err != nil || pidNum <= 1 {
		return fmt.Errorf("invalid SMB session PID '%s'", pid)
	}

	if m.mockMode || runtime.GOOS != "linux" {
		return nil
	}

	sessions, listErr := m.ListSmbSessions()
	if listErr != nil {
		return listErr
	}
	found := false
	for _, s := range sessions {
		if s.PID == cleanPID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("SMB session PID %s is not an active smbd session", cleanPID)
	}

	if out, kErr := m.execCmd(5*time.Second, "smbcontrol", cleanPID, "shutdown"); kErr != nil {
		if _, pErr := exec.Command("kill", "-TERM", cleanPID).CombinedOutput(); pErr != nil {
			return fmt.Errorf("failed disconnecting SMB session %s: %v (%s)", cleanPID, kErr, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
