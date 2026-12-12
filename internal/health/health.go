// Package health is a tiny process-wide registry of user-facing warnings
// (power, environment, link health) that the control server surfaces in
// /api/status ("warnings") and the web UI. Any package may Set/Clear by a
// stable id; callers own their ids (e.g. "power.on_battery", "env.tetrd").
package health

import (
	"sort"
	"sync"
	"time"
)

type Level string

const (
	Info Level = "info"
	Warn Level = "warn"
	Crit Level = "crit"
)

type Warning struct {
	ID     string    `json:"id"`
	Level  Level     `json:"level"`
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Fix    string    `json:"fix,omitempty"`
	Since  time.Time `json:"since"`
}

var (
	mu    sync.Mutex
	items = map[string]Warning{}
)

// Set adds or updates a warning. Since is kept from the first Set while the
// id stays present.
func Set(id string, level Level, title, detail, fix string) {
	mu.Lock()
	defer mu.Unlock()
	w := Warning{ID: id, Level: level, Title: title, Detail: detail, Fix: fix, Since: time.Now()}
	if old, ok := items[id]; ok {
		w.Since = old.Since
	}
	items[id] = w
}

// Clear removes a warning; unknown ids are ignored.
func Clear(id string) {
	mu.Lock()
	delete(items, id)
	mu.Unlock()
}

func rank(l Level) int {
	switch l {
	case Crit:
		return 0
	case Warn:
		return 1
	}
	return 2
}

// List returns a snapshot sorted crit > warn > info, then by id.
func List() []Warning {
	mu.Lock()
	out := make([]Warning, 0, len(items))
	for _, w := range items {
		out = append(out, w)
	}
	mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if rank(out[i].Level) != rank(out[j].Level) {
			return rank(out[i].Level) < rank(out[j].Level)
		}
		return out[i].ID < out[j].ID
	})
	return out
}
