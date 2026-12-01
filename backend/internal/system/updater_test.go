package system

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateManager_CheckForUpdatesAndInstall(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "update_state.json")
	um := NewUpdateManager(true)
	um.statePath = stateFile

	um.mu.Lock()
	um.status.CurrentCommit = "aaaaaaa111111111111111111111111111111111"
	um.status.CurrentShort = "aaaaaaa"
	um.mu.Unlock()

	notifiedCount := 0
	um.SetOnUpdateAvailable(func(st UpdateStatus) {
		notifiedCount++
	})

	// 1. Simulate newer commit on GitHub
	um.fetchRemote = func(ctx context.Context, localSHA string) (githubCommitResp, int, []UpdateCommit, error) {
		var latest githubCommitResp
		latest.SHA = "bbbbbbb222222222222222222222222222222222"
		latest.Commit.Message = "feat: awesome new release"
		latest.Commit.Author.Date = time.Now()
		commits := []UpdateCommit{
			{
				SHA:     latest.SHA,
				Short:   "bbbbbbb",
				Message: "feat: awesome new release",
				Author:  "Developer",
				Date:    "2026-11-30 11:00",
			},
		}
		return latest, 1, commits, nil
	}

	st, err := um.CheckForUpdates()
	if err != nil {
		t.Fatalf("CheckForUpdates failed: %v", err)
	}
	if !st.UpdateAvailable || st.State != "UPDATE_AVAILABLE" {
		t.Fatalf("expected UpdateAvailable=true / UPDATE_AVAILABLE, got %+v", st)
	}
	if st.CommitsBehind != 1 || len(st.PendingCommits) != 1 || st.LatestShort != "bbbbbbb" {
		t.Fatalf("unexpected changelog / latest commit: %+v", st)
	}
	if notifiedCount != 1 {
		t.Fatalf("expected onUpdateAvailable callback once, got %d", notifiedCount)
	}

	// Calling CheckForUpdates again for the same remote SHA must not duplicate notification
	if _, err := um.CheckForUpdates(); err != nil {
		t.Fatalf("second CheckForUpdates failed: %v", err)
	}
	if notifiedCount != 1 {
		t.Fatalf("expected duplicate check for same commit not to re-notify, got %d", notifiedCount)
	}

	// 2. Install update (mock mode simulates pull & build)
	if err := um.InstallUpdate(); err != nil {
		t.Fatalf("InstallUpdate failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur := um.GetStatus()
		if cur.State == "UP_TO_DATE" {
			if cur.CurrentShort != "bbbbbbb" || cur.UpdateAvailable {
				t.Fatalf("expected updated commit bbbbbbb and UpdateAvailable=false, got %+v", cur)
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for mock InstallUpdate to complete, state=%+v", um.GetStatus())
}

func TestUpdateManager_RejectsCheckDuringInstallAndRollsBackFailedBuild(t *testing.T) {
	um := NewUpdateManager(false)
	um.mockMode = false // force non-mock execution path even on non-Linux test hosts
	um.statePath = filepath.Join(t.TempDir(), "update_state.json")
	um.repoDir = t.TempDir()

	// 1. CheckForUpdates must not run or overwrite state while INSTALLING
	um.mu.Lock()
	um.status.State = "INSTALLING"
	um.mu.Unlock()
	if _, err := um.CheckForUpdates(); err == nil {
		t.Fatalf("expected CheckForUpdates to fail while INSTALLING")
	}
	if st := um.GetStatus(); st.State != "INSTALLING" {
		t.Fatalf("expected state to remain INSTALLING, got %q", st.State)
	}

	// 2. Failed build during real executeInstall must git reset --hard to prevSHA
	um.mu.Lock()
	um.status.State = "UPDATE_AVAILABLE"
	um.mu.Unlock()

	var gitCalls []string
	um.runGitFn = func(ctx context.Context, dir string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		gitCalls = append(gitCalls, joined)
		if joined == "rev-parse HEAD" {
			return "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil
		}
		return "ok", nil
	}
	um.buildAndRun = func(ctx context.Context) error {
		return fmt.Errorf("simulated compile error")
	}

	if err := um.InstallUpdate(); err != nil {
		t.Fatalf("InstallUpdate failed to start: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := um.GetStatus()
		if st.State == "ERROR" {
			foundReset := false
			for _, call := range gitCalls {
				if call == "reset --hard 1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
					foundReset = true
					break
				}
			}
			if !foundReset {
				t.Fatalf("expected git reset --hard to prevSHA on build failure, got calls: %v", gitCalls)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for failed build rollback, state=%+v", um.GetStatus())
}

