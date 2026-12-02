// Package onlinestat is the online user snapshot a running V2bX writes and
// "V2bX online" reads. Every process writes its own file, so the multi process
// mode needs no coordination and no listening socket is opened.
package onlinestat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Interval is how often a running V2bX rewrites its snapshot.
const Interval = 10 * time.Second

// MaxAge is how old a snapshot may be before it is treated as left behind by a
// process that died without removing it.
const MaxAge = 6 * Interval

type IP struct {
	IP    string `json:"ip"`
	Conns int    `json:"conns"`
}

// User is one panel user on one node.
type User struct {
	Node        string    `json:"node"`
	UID         int       `json:"uid"`
	Name        string    `json:"name,omitempty"`
	DeviceLimit int       `json:"device_limit,omitempty"`
	Conns       int       `json:"conns"`
	IPs         []IP      `json:"ips"`
	LastSeen    time.Time `json:"last_seen"`
}

type Snapshot struct {
	Instance  string    `json:"instance"`
	PID       int       `json:"pid"`
	UpdatedAt time.Time `json:"updated_at"`
	Users     []User    `json:"users"`
}

// Dir is where the snapshots live: /run is a root only tmpfs, so client IPs
// never reach the disk and nothing survives a reboot.
func Dir() string {
	if info, err := os.Stat("/run"); err == nil && info.IsDir() {
		return "/run/V2bX/online"
	}
	return filepath.Join(os.TempDir(), "V2bX-online")
}

// InstanceName derives the snapshot name from the config path, so the single
// process config.json and every nodes/<name>.json get a stable file each.
func InstanceName(configPath string) string {
	name := strings.TrimSuffix(filepath.Base(configPath), filepath.Ext(configPath))
	name = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, name)
	if name == "" || name == "." || name == ".." {
		return "v2bx"
	}
	return name
}

func path(dir, instance string) string {
	return filepath.Join(dir, instance+".json")
}

// Write replaces the snapshot of instance atomically, so a reader never sees a
// half written file.
func Write(dir string, s *Snapshot) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+s.Instance+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path(dir, s.Instance))
}

func Remove(dir, instance string) {
	_ = os.Remove(path(dir, instance))
}

// ReadAll returns the snapshots updated within maxAge of now, sorted by
// instance, and how many were skipped as stale.
func ReadAll(dir string, now time.Time, maxAge time.Duration) ([]Snapshot, int, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, 0, err
	}
	var out []Snapshot
	stale := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, 0, err
		}
		var s Snapshot
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, 0, fmt.Errorf("%s: %w", file, err)
		}
		if now.Sub(s.UpdatedAt) > maxAge {
			stale++
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Instance < out[j].Instance })
	return out, stale, nil
}
