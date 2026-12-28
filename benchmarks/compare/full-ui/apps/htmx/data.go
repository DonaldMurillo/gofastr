package main

import (
	"fmt"
	"strings"
	"sync"
)

type ServiceItem struct {
	ID             int       `json:"id"`
	Slug           string    `json:"slug"`
	Name           string    `json:"name"`
	Category       string    `json:"category"`
	Region         string    `json:"region"`
	Status         string    `json:"status"`
	LatencyMs      int       `json:"latency_ms"`
	LatencyHistory []float64 `json:"latency_history"`
	Favorited      bool      `json:"favorited"`
	Archived       bool      `json:"archived"`
	Owner          string    `json:"owner"`
	Version        string    `json:"version"`
}

type WorkspaceSettings struct {
	WorkspaceName   string `json:"workspace_name"`
	Region          string `json:"region"`
	AlertsEmail     string `json:"alerts_email"`
	APIKey          string `json:"api_key"`
	MaintenanceDate string `json:"maintenance_date"`
}

type Store struct {
	mu       sync.RWMutex
	items    []ServiceItem
	settings WorkspaceSettings
}

func NewStore() *Store {
	s := &Store{}
	s.Reset()
	return s
}

func (s *Store) Reset() {
	prefixes := []string{"Alpha", "Beta", "Gamma", "Delta", "Epsilon"}
	nouns := []string{"Service", "Pipeline", "Worker", "Gateway"}
	categories := []string{"compute", "storage", "network", "security"}
	regions := []string{"us-east", "eu-west", "ap-south"}
	owners := []string{"platform", "core-infra", "edge", "secops"}

	items := make([]ServiceItem, 200)
	for i := range items {
		id := i + 1
		status := "healthy"
		switch {
		case id%20 == 0:
			status = "maintenance"
		case id%7 == 0:
			status = "degraded"
		}
		baseLat := 12 + (id*7)%180
		hist := make([]float64, 12)
		for h := range hist {
			delta := ((id*3 + h*11) % 25) - 10
			v := baseLat + delta
			if v < 5 {
				v = 5
			}
			hist[h] = float64(v)
		}
		items[i] = ServiceItem{
			ID:             id,
			Slug:           fmt.Sprintf("item-%03d", id),
			Name:           fmt.Sprintf("%s %s %03d", prefixes[i%len(prefixes)], nouns[i%len(nouns)], id),
			Category:       categories[i%len(categories)],
			Region:         regions[i%len(regions)],
			Status:         status,
			LatencyMs:      baseLat,
			LatencyHistory: hist,
			Favorited:      id%5 == 0,
			Archived:       false,
			Owner:          owners[i%len(owners)],
			Version:        fmt.Sprintf("v2.%d.%d", id%9, id%15),
		}
	}

	s.mu.Lock()
	s.items = items
	s.settings = WorkspaceSettings{
		WorkspaceName:   "PulseBench Production",
		Region:          "us-east",
		AlertsEmail:     "ops@pulsebench.example",
		APIKey:          "pb_live_9f4a2e8c7d1b", // not-a-secret: deterministic benchmark fixture value for password toggle
		MaintenanceDate: "2026-12-20",
	}
	s.mu.Unlock()
}

type OverviewStats struct {
	Total       int
	Healthy     int
	Favorited   int
	AvgLatency  int
	Degraded    int
	Maintenance int
}

func (s *Store) Stats() OverviewStats {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out OverviewStats
	sumLatency := 0
	for _, it := range s.items {
		if it.Archived {
			continue
		}
		out.Total++
		sumLatency += it.LatencyMs
		if it.Favorited {
			out.Favorited++
		}
		switch it.Status {
		case "healthy":
			out.Healthy++
		case "degraded":
			out.Degraded++
		case "maintenance":
			out.Maintenance++
		}
	}
	if out.Total > 0 {
		out.AvgLatency = sumLatency / out.Total
	}
	return out
}

func (s *Store) List(query, category string, page, pageSize int) (items []ServiceItem, total int, totalPages int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	q := strings.ToLower(strings.TrimSpace(query))
	cat := strings.ToLower(strings.TrimSpace(category))

	s.mu.RLock()
	defer s.mu.RUnlock()

	matched := make([]ServiceItem, 0, len(s.items))
	for _, it := range s.items {
		if it.Archived {
			continue
		}
		if cat != "" && cat != "all" && it.Category != cat {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(it.Name), q) && !strings.Contains(it.Category, q) && !strings.Contains(it.Region, q) {
			continue
		}
		matched = append(matched, it)
	}
	total = len(matched)
	totalPages = (total + pageSize - 1) / pageSize
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * pageSize
	if start >= total {
		return nil, total, totalPages
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	out := make([]ServiceItem, end-start)
	copy(out, matched[start:end])
	return out, total, totalPages
}

func (s *Store) Get(id int) (ServiceItem, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id < 1 || id > len(s.items) {
		return ServiceItem{}, false
	}
	return s.items[id-1], true
}

func (s *Store) ToggleFavorite(id int) (ServiceItem, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id < 1 || id > len(s.items) {
		return ServiceItem{}, false
	}
	s.items[id-1].Favorited = !s.items[id-1].Favorited
	return s.items[id-1], true
}

func (s *Store) Archive(id int) (ServiceItem, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id < 1 || id > len(s.items) {
		return ServiceItem{}, false
	}
	s.items[id-1].Archived = true
	return s.items[id-1], true
}

func (s *Store) Settings() WorkspaceSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *Store) UpdateSettings(next WorkspaceSettings) {
	s.mu.Lock()
	s.settings = next
	s.mu.Unlock()
}

func (s *Store) PaletteCommands() []ServiceItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ServiceItem, 0, 20)
	for i := 0; i < len(s.items) && len(out) < 20; i++ {
		out = append(out, s.items[i])
	}
	return out
}
