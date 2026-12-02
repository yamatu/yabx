package onlinestat

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInstanceName(t *testing.T) {
	cases := map[string]string{
		"/etc/V2bX/config.json":        "config",
		"/etc/V2bX/nodes/rexhttp.json": "rexhttp",
		"/etc/V2bX/nodes/a b/c$d.json": "c_d",
	}
	for in, want := range cases {
		if got := InstanceName(in); got != want {
			t.Errorf("InstanceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWriteReadAllSkipsStaleSnapshots(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "online")
	now := time.Now()
	fresh := &Snapshot{Instance: "b", PID: 2, UpdatedAt: now, Users: []User{{Node: "n", UID: 1, Conns: 3}}}
	old := &Snapshot{Instance: "a", PID: 1, UpdatedAt: now.Add(-2 * MaxAge)}
	for _, s := range []*Snapshot{fresh, old} {
		if err := Write(dir, s); err != nil {
			t.Fatal(err)
		}
	}
	// Rewriting replaces the file instead of appending to it.
	if err := Write(dir, fresh); err != nil {
		t.Fatal(err)
	}

	snaps, stale, err := ReadAll(dir, now, MaxAge)
	if err != nil {
		t.Fatal(err)
	}
	if stale != 1 || len(snaps) != 1 || snaps[0].Instance != "b" || snaps[0].Users[0].Conns != 3 {
		t.Fatalf("snaps=%+v stale=%d", snaps, stale)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".*")); len(leftovers) != 0 {
		t.Fatalf("temp files left behind: %v", leftovers)
	}

	Remove(dir, "b")
	if _, err := os.Stat(filepath.Join(dir, "b.json")); !os.IsNotExist(err) {
		t.Fatalf("snapshot not removed: %v", err)
	}
}

func TestReadAllOfAMissingDirectoryIsEmpty(t *testing.T) {
	snaps, stale, err := ReadAll(filepath.Join(t.TempDir(), "gone"), time.Now(), MaxAge)
	if err != nil || len(snaps) != 0 || stale != 0 {
		t.Fatalf("snaps=%v stale=%d err=%v", snaps, stale, err)
	}
}
