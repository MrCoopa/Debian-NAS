package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var validDashboardTiles = []string{
	"cpu_chart",
	"cpu_gauge",
	"filesystems",
	"load_avg",
	"memory",
	"services",
	"system_time",
	"updates",
	"uptime",
	"network",
	"disk_io",
	"smart",
}

var validDashboardTileSet = func() map[string]bool {
	m := make(map[string]bool, len(validDashboardTiles))
	for _, id := range validDashboardTiles {
		m[id] = true
	}
	return m
}()

var validSectionColors = map[string]string{
	"blue":    "#008be5",
	"emerald": "#10b981",
	"amber":   "#f59e0b",
	"purple":  "#a855f7",
	"rose":    "#f43f5e",
	"slate":   "#64748b",
}

// DashboardSection represents a thematic group of dashboard tiles.
type DashboardSection struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Color   string   `json:"color"`
	Columns int      `json:"columns"`
	Tiles   []string `json:"tiles"`
}

func (sec DashboardSection) AccentHex() string {
	if hex, ok := validSectionColors[sec.Color]; ok {
		return hex
	}
	return "#008be5"
}

func (sec DashboardSection) SafeColumns() int {
	if sec.Columns < 1 || sec.Columns > 4 {
		return 3
	}
	return sec.Columns
}

// DashboardLayout holds the NAS-persisted user layout for both multi-column (1..4) and thematic section views.
type DashboardLayout struct {
	Mode        string             `json:"mode"`         // "columns" or "sections"
	ColumnCount int                `json:"column_count"` // 1..4 (default 3)
	Columns     [][]string         `json:"columns"`      // 4 column slots of tile IDs
	Sections    []DashboardSection `json:"sections"`     // thematic groups
	Hidden      []string           `json:"hidden"`       // hidden tile IDs
}

func (dl DashboardLayout) SafeColumnCount() int {
	if dl.ColumnCount < 1 || dl.ColumnCount > 4 {
		return 3
	}
	return dl.ColumnCount
}

func (dl DashboardLayout) IsTileHidden(tileID string) bool {
	for _, h := range dl.Hidden {
		if h == tileID {
			return true
		}
	}
	return false
}

func (dl DashboardLayout) VisibleColumnTiles(colIdx int) []string {
	if colIdx < 0 || colIdx >= len(dl.Columns) {
		return nil
	}
	var out []string
	for _, t := range dl.Columns[colIdx] {
		if !dl.IsTileHidden(t) {
			out = append(out, t)
		}
	}
	return out
}

// VisibleEffectiveColumns returns SafeColumnCount() columns, folding any visible tiles from higher column slots into the last active column.
func (dl DashboardLayout) VisibleEffectiveColumns() [][]string {
	n := dl.SafeColumnCount()
	out := make([][]string, n)
	for i := 0; i < n; i++ {
		out[i] = []string{}
	}
	for colIdx := 0; colIdx < len(dl.Columns); colIdx++ {
		dest := colIdx
		if dest >= n {
			dest = n - 1
		}
		for _, t := range dl.Columns[colIdx] {
			if !dl.IsTileHidden(t) {
				out[dest] = append(out[dest], t)
			}
		}
	}
	return out
}

func (dl DashboardLayout) VisibleSectionTiles(sec DashboardSection) []string {
	var out []string
	for _, t := range sec.Tiles {
		if !dl.IsTileHidden(t) {
			out = append(out, t)
		}
	}
	return out
}

func (dl DashboardLayout) JSON() string {
	b, err := json.Marshal(dl)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func DefaultDashboardLayout() DashboardLayout {
	return DashboardLayout{
		Mode:        "columns",
		ColumnCount: 3,
		Columns: [][]string{
			{"cpu_chart", "cpu_gauge", "filesystems"},
			{"load_avg", "memory", "services", "system_time", "updates"},
			{"uptime", "network", "disk_io", "smart"},
			{},
		},
		Sections: []DashboardSection{
			{
				ID:      "sec-perf",
				Title:   "System & Performance",
				Color:   "blue",
				Columns: 3,
				Tiles:   []string{"cpu_chart", "cpu_gauge", "load_avg", "memory"},
			},
			{
				ID:      "sec-storage",
				Title:   "Storage & Disks",
				Color:   "emerald",
				Columns: 2,
				Tiles:   []string{"filesystems", "disk_io", "smart"},
			},
			{
				ID:      "sec-network",
				Title:   "Network & Services",
				Color:   "purple",
				Columns: 2,
				Tiles:   []string{"network", "services"},
			},
			{
				ID:      "sec-host",
				Title:   "Host & Maintenance",
				Color:   "amber",
				Columns: 3,
				Tiles:   []string{"uptime", "system_time", "updates"},
			},
		},
		Hidden: []string{},
	}
}

func cloneDashboardLayout(in DashboardLayout) DashboardLayout {
	out := DashboardLayout{
		Mode:        in.Mode,
		ColumnCount: in.ColumnCount,
		Columns:     make([][]string, len(in.Columns)),
		Sections:    make([]DashboardSection, len(in.Sections)),
		Hidden:      append([]string{}, in.Hidden...),
	}
	for i, col := range in.Columns {
		out.Columns[i] = append([]string{}, col...)
	}
	for i, sec := range in.Sections {
		out.Sections[i] = DashboardSection{
			ID:      sec.ID,
			Title:   sec.Title,
			Color:   sec.Color,
			Columns: sec.Columns,
			Tiles:   append([]string{}, sec.Tiles...),
		}
	}
	if out.Hidden == nil {
		out.Hidden = []string{}
	}
	return out
}

func defaultColumnForTile(tileID string) int {
	def := DefaultDashboardLayout()
	for colIdx, col := range def.Columns {
		for _, id := range col {
			if id == tileID {
				return colIdx
			}
		}
	}
	return 0
}

func sanitizeSectionTitle(s string, idx int) string {
	clean := strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	runes := []rune(clean)
	if len(runes) > 60 {
		clean = strings.TrimSpace(string(runes[:60]))
	}
	if clean == "" {
		return fmt.Sprintf("Section %d", idx+1)
	}
	return clean
}

func sanitizeSectionID(s string, idx int) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 40 {
		out = out[:40]
	}
	if out == "" {
		return fmt.Sprintf("sec-%d", idx+1)
	}
	return out
}

func normalizeDashboardLayout(in DashboardLayout) DashboardLayout {
	def := DefaultDashboardLayout()
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	if mode != "sections" {
		mode = "columns"
	}
	gridCols := in.ColumnCount
	if gridCols < 1 || gridCols > 4 {
		gridCols = 3
	}

	// 1. Normalize Hidden list
	hiddenSeen := make(map[string]bool)
	hidden := make([]string, 0)
	for _, h := range in.Hidden {
		id := strings.TrimSpace(h)
		if validDashboardTileSet[id] && !hiddenSeen[id] {
			hiddenSeen[id] = true
			hidden = append(hidden, id)
		}
	}

	// 2. Normalize 4 Column slots (every known tile appears exactly once across columns)
	cols := make([][]string, 4)
	for i := 0; i < 4; i++ {
		cols[i] = []string{}
	}
	colSeen := make(map[string]bool, len(validDashboardTiles))
	if len(in.Columns) > 0 {
		for i := 0; i < len(in.Columns) && i < 4; i++ {
			for _, rawID := range in.Columns[i] {
				id := strings.TrimSpace(rawID)
				if validDashboardTileSet[id] && !colSeen[id] {
					colSeen[id] = true
					cols[i] = append(cols[i], id)
				}
			}
		}
	}
	for _, id := range validDashboardTiles {
		if !colSeen[id] {
			targetCol := defaultColumnForTile(id)
			cols[targetCol] = append(cols[targetCol], id)
			colSeen[id] = true
		}
	}

	// 3. Normalize Thematic Sections (1..12 sections; every known tile appears exactly once across sections)
	var secs []DashboardSection
	srcSecs := in.Sections
	if len(srcSecs) == 0 {
		srcSecs = def.Sections
	}
	if len(srcSecs) > 12 {
		srcSecs = srcSecs[:12]
	}

	secSeenTiles := make(map[string]bool, len(validDashboardTiles))
	secIDSeen := make(map[string]bool)
	for idx, rawSec := range srcSecs {
		secID := sanitizeSectionID(rawSec.ID, idx)
		if secIDSeen[secID] {
			secID = fmt.Sprintf("%s-%d", secID, idx+1)
		}
		secIDSeen[secID] = true

		colCount := rawSec.Columns
		if colCount < 1 || colCount > 4 {
			colCount = 3
		}
		color := strings.ToLower(strings.TrimSpace(rawSec.Color))
		if _, ok := validSectionColors[color]; !ok {
			color = "blue"
		}

		tiles := []string{}
		for _, rawID := range rawSec.Tiles {
			id := strings.TrimSpace(rawID)
			if validDashboardTileSet[id] && !secSeenTiles[id] {
				secSeenTiles[id] = true
				tiles = append(tiles, id)
			}
		}

		secs = append(secs, DashboardSection{
			ID:      secID,
			Title:   sanitizeSectionTitle(rawSec.Title, idx),
			Color:   color,
			Columns: colCount,
			Tiles:   tiles,
		})
	}
	if len(secs) == 0 {
		secs = cloneDashboardLayout(def).Sections
		for _, sec := range secs {
			for _, id := range sec.Tiles {
				secSeenTiles[id] = true
			}
		}
	}
	for _, id := range validDashboardTiles {
		if !secSeenTiles[id] {
			secs[0].Tiles = append(secs[0].Tiles, id)
			secSeenTiles[id] = true
		}
	}

	return DashboardLayout{
		Mode:        mode,
		ColumnCount: gridCols,
		Columns:     cols,
		Sections:    secs,
		Hidden:      hidden,
	}
}

type DashboardLayoutStore struct {
	mu     sync.RWMutex
	path   string
	layout DashboardLayout
}

func NewDashboardLayoutStore(mockMode bool, storageDir string) *DashboardLayoutStore {
	s := &DashboardLayoutStore{
		layout: DefaultDashboardLayout(),
	}
	if !mockMode && strings.TrimSpace(storageDir) != "" {
		s.path = filepath.Join(storageDir, "dashboard_layout.json")
		s.loadFromDisk()
	}
	return s
}

func (s *DashboardLayoutStore) loadFromDisk() {
	if s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var parsed DashboardLayout
	if err := json.Unmarshal(data, &parsed); err != nil {
		return
	}
	s.layout = normalizeDashboardLayout(parsed)
}

func (s *DashboardLayoutStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.layout, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *DashboardLayoutStore) Get() DashboardLayout {
	if s == nil {
		return DefaultDashboardLayout()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneDashboardLayout(s.layout)
}

func (s *DashboardLayoutStore) Save(next DashboardLayout) (DashboardLayout, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.layout = normalizeDashboardLayout(next)
	err := s.saveLocked()
	return cloneDashboardLayout(s.layout), err
}

func (s *DashboardLayoutStore) SetMode(mode string) (DashboardLayout, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := cloneDashboardLayout(s.layout)
	cur.Mode = mode
	s.layout = normalizeDashboardLayout(cur)
	err := s.saveLocked()
	return cloneDashboardLayout(s.layout), err
}

func (s *DashboardLayoutStore) SetColumnCount(cols int) (DashboardLayout, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := cloneDashboardLayout(s.layout)
	cur.ColumnCount = cols
	s.layout = normalizeDashboardLayout(cur)
	err := s.saveLocked()
	return cloneDashboardLayout(s.layout), err
}

func (s *DashboardLayoutStore) Reset() (DashboardLayout, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.layout = DefaultDashboardLayout()
	err := s.saveLocked()
	return cloneDashboardLayout(s.layout), err
}

type saveDashboardLayoutRequest struct {
	Reset           bool               `json:"reset"`
	ModeOnly        string             `json:"mode_only"`
	ColumnCountOnly int                `json:"column_count_only"`
	Mode            string             `json:"mode"`
	ColumnCount     int                `json:"column_count"`
	Columns         [][]string         `json:"columns"`
	Sections        []DashboardSection `json:"sections"`
	Hidden          []string           `json:"hidden"`
}

func (s *Server) getDashboardLayout() DashboardLayout {
	if s == nil || s.dashLayout == nil {
		return DefaultDashboardLayout()
	}
	return s.dashLayout.Get()
}

func (s *Server) handleGetDashboardLayout(w http.ResponseWriter, r *http.Request) {
	s.jsonResponse(w, http.StatusOK, s.getDashboardLayout())
}

func (s *Server) handleSaveDashboardLayout(w http.ResponseWriter, r *http.Request) {
	if s.dashLayout == nil {
		s.errorResponse(w, http.StatusInternalServerError, "dashboard layout store not initialized")
		return
	}
	var req saveDashboardLayoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.errorResponse(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	var (
		updated DashboardLayout
		err     error
	)
	if req.Reset {
		updated, err = s.dashLayout.Reset()
	} else if strings.TrimSpace(req.ModeOnly) != "" {
		updated, err = s.dashLayout.SetMode(req.ModeOnly)
	} else if req.ColumnCountOnly >= 1 && req.ColumnCountOnly <= 4 {
		updated, err = s.dashLayout.SetColumnCount(req.ColumnCountOnly)
	} else {
		updated, err = s.dashLayout.Save(DashboardLayout{
			Mode:        req.Mode,
			ColumnCount: req.ColumnCount,
			Columns:     req.Columns,
			Sections:    req.Sections,
			Hidden:      req.Hidden,
		})
	}
	if err != nil {
		s.errorResponse(w, http.StatusInternalServerError, "failed saving dashboard layout: "+err.Error())
		return
	}
	s.jsonResponse(w, http.StatusOK, updated)
}
