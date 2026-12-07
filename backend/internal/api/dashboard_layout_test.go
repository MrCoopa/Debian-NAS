package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardLayoutStore_PersistenceAndNormalization(t *testing.T) {
	dir := t.TempDir()
	store := NewDashboardLayoutStore(false, dir)

	def := store.Get()
	if def.Mode != "columns" || def.ColumnCount != 3 || len(def.Columns) != 4 || len(def.Sections) != 4 {
		t.Fatalf("unexpected default layout: %+v", def)
	}

	// Save custom thematic layout with missing tiles, duplicate tiles, and hidden tile
	saved, err := store.Save(DashboardLayout{
		Mode: "sections",
		Columns: [][]string{
			{"smart", "smart", "invalid_tile"},
			{"memory"},
			{},
		},
		Sections: []DashboardSection{
			{
				ID:      "my-storage",
				Title:   "  Mein Speicher & ZFS  ",
				Color:   "emerald",
				Columns: 2,
				Tiles:   []string{"filesystems", "smart", "filesystems"},
			},
			{
				ID:      "my-perf",
				Title:   "",
				Color:   "invalid_color",
				Columns: 99,
				Tiles:   []string{"cpu_gauge", "memory"},
			},
		},
		Hidden: []string{"uptime", "uptime", "bogus"},
	})
	if err != nil {
		t.Fatalf("store.Save failed: %v", err)
	}
	if saved.Mode != "sections" {
		t.Fatalf("expected mode=sections, got %q", saved.Mode)
	}
	if len(saved.Hidden) != 1 || saved.Hidden[0] != "uptime" {
		t.Fatalf("expected deduplicated valid hidden=['uptime'], got %+v", saved.Hidden)
	}
	if saved.Sections[0].Title != "Mein Speicher & ZFS" || saved.Sections[0].Color != "emerald" || saved.Sections[0].Columns != 2 {
		t.Fatalf("unexpected section[0]: %+v", saved.Sections[0])
	}
	if saved.Sections[1].Title != "Section 2" || saved.Sections[1].Color != "blue" || saved.Sections[1].Columns != 3 {
		t.Fatalf("expected sanitized fallback title/color/cols on section[1], got %+v", saved.Sections[1])
	}

	// Every valid tile must exist exactly once across columns AND across sections
	colCount := 0
	for _, c := range saved.Columns {
		colCount += len(c)
	}
	secCount := 0
	for _, s := range saved.Sections {
		secCount += len(s.Tiles)
	}
	if colCount != len(validDashboardTiles) || secCount != len(validDashboardTiles) {
		t.Fatalf("expected all %d tiles preserved without duplicates: colCount=%d secCount=%d", len(validDashboardTiles), colCount, secCount)
	}

	// Reload from disk in a fresh store instance
	reloaded := NewDashboardLayoutStore(false, dir).Get()
	if reloaded.Mode != "sections" || reloaded.Sections[0].Title != "Mein Speicher & ZFS" || !reloaded.IsTileHidden("uptime") {
		t.Fatalf("reloaded layout did not match saved state: %+v", reloaded)
	}
	if _, statErr := filepath.Abs(filepath.Join(dir, "dashboard_layout.json")); statErr != nil {
		t.Fatal(statErr)
	}
}

func TestDashboardLayoutAPI_SwitchRenderAndReset(t *testing.T) {
	srv := createTestServer(t)
	srv.dashLayout = NewDashboardLayoutStore(false, t.TempDir())
	handler := srv.Routes()

	// 1. Save custom thematic layout via API
	payload := map[string]any{
		"mode": "sections",
		"sections": []map[string]any{
			{
				"id":      "custom-nas-core",
				"title":   "Kern-System & Speicher",
				"color":   "purple",
				"columns": 2,
				"tiles":   []string{"memory", "filesystems"},
			},
		},
		"hidden": []string{"system_time"},
	}
	bodyBytes, _ := json.Marshal(payload)
	postReq := httptest.NewRequest("POST", "/api/v1/system/dashboard-layout", bytes.NewReader(bodyBytes))
	postReq.Header.Set("Content-Type", "application/json")
	postRR := httptest.NewRecorder()
	handler.ServeHTTP(postRR, postReq)
	if postRR.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/system/dashboard-layout failed: status=%d body=%s", postRR.Code, postRR.Body.String())
	}

	// 2. Partial /ui/partials/system must render thematic section header & hide system_time tile
	partReq := httptest.NewRequest("GET", "/ui/partials/system", nil)
	partRR := httptest.NewRecorder()
	handler.ServeHTTP(partRR, partReq)
	if partRR.Code != http.StatusOK {
		t.Fatalf("GET /ui/partials/system failed: status=%d", partRR.Code)
	}
	html := partRR.Body.String()
	if !strings.Contains(html, "dash-sections-stack") || !strings.Contains(html, "Kern-System &amp; Speicher") || !strings.Contains(html, "dash-cols-2") {
		t.Fatalf("expected thematic section rendering in partial HTML, got:\n%s", html)
	}
	if strings.Contains(html, "System time") {
		t.Fatalf("expected hidden tile 'system_time' not to render in partial HTML")
	}

	// 3. Quick mode switch back to 3-columns
	modeReq := httptest.NewRequest("POST", "/api/v1/system/dashboard-layout", strings.NewReader(`{"mode_only":"columns"}`))
	modeReq.Header.Set("Content-Type", "application/json")
	modeRR := httptest.NewRecorder()
	handler.ServeHTTP(modeRR, modeReq)
	if modeRR.Code != http.StatusOK {
		t.Fatalf("mode_only switch failed: %d", modeRR.Code)
	}

	partRR2 := httptest.NewRecorder()
	handler.ServeHTTP(partRR2, httptest.NewRequest("GET", "/ui/partials/system", nil))
	html2 := partRR2.Body.String()
	if !strings.Contains(html2, "omv-dashboard-grid") || strings.Contains(html2, "System time") {
		t.Fatalf("expected columns mode with hidden tile still respected")
	}

	// 4. Reset restores default columns & unhides all tiles
	resetReq := httptest.NewRequest("POST", "/api/v1/system/dashboard-layout", strings.NewReader(`{"reset":true}`))
	resetReq.Header.Set("Content-Type", "application/json")
	resetRR := httptest.NewRecorder()
	handler.ServeHTTP(resetRR, resetReq)
	if resetRR.Code != http.StatusOK {
		t.Fatalf("reset failed: %d", resetRR.Code)
	}

	partRR3 := httptest.NewRecorder()
	handler.ServeHTTP(partRR3, httptest.NewRequest("GET", "/ui/partials/system", nil))
	if !strings.Contains(partRR3.Body.String(), "System time") {
		t.Fatalf("expected 'System time' tile to reappear after reset")
	}
}
