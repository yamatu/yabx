package cmd

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/common/onlinestat"
)

func TestEstimateDevices(t *testing.T) {
	cases := []struct{ conns, ips, per, want int }{
		{0, 0, 30, 0},
		{0, 1, 30, 1}, // hysteria2 reports IPs only
		{12, 1, 30, 1},
		{31, 1, 30, 2},
		{200, 2, 30, 7},
		{5, 4, 30, 4},
		{5, 1, 0, 5},
	}
	for _, c := range cases {
		if got := estimateDevices(c.conns, c.ips, c.per); got != c.want {
			t.Errorf("estimateDevices(%d, %d, %d) = %d, want %d", c.conns, c.ips, c.per, got, c.want)
		}
	}
}

func TestRankOnlineUsersMergesNodesAndFlagsSharing(t *testing.T) {
	snaps := []onlinestat.Snapshot{
		{Instance: "a", Users: []onlinestat.User{
			{Node: "n1", UID: 1, Name: "alice", DeviceLimit: 2, Conns: 50, IPs: []onlinestat.IP{{IP: "1.1.1.1", Conns: 50}}},
			{Node: "n1", UID: 2, Conns: 10, IPs: []onlinestat.IP{{IP: "2.2.2.2", Conns: 10}}},
			{Node: "n1", UID: 3, Conns: 20, IPs: []onlinestat.IP{
				{IP: "3.0.0.1", Conns: 5}, {IP: "3.0.0.2", Conns: 5}, {IP: "3.0.0.3", Conns: 5}, {IP: "3.0.0.4", Conns: 5}}},
		}},
		{Instance: "b", Users: []onlinestat.User{
			{Node: "n2", UID: 1, Conns: 40, IPs: []onlinestat.IP{{IP: "1.1.1.1", Conns: 10}, {IP: "9.9.9.9", Conns: 30}}},
		}},
	}
	got := rankOnlineUsers(snaps, 30, 3)
	if len(got) != 3 {
		t.Fatalf("got %d users", len(got))
	}
	alice := got[0]
	if alice.UID != 1 || alice.Name != "alice" || alice.Conns != 90 || len(alice.IPs) != 2 || len(alice.Nodes) != 2 {
		t.Fatalf("alice = %+v", alice)
	}
	if alice.IPs[0] != (onlinestat.IP{IP: "1.1.1.1", Conns: 60}) {
		t.Fatalf("alice IPs = %+v", alice.IPs)
	}
	if alice.Devices != 3 || alice.Status != statusOver {
		t.Fatalf("alice devices/status = %d/%s, want 3/over_limit", alice.Devices, alice.Status)
	}
	if got[1].UID != 3 || got[1].Devices != 4 || got[1].Status != statusSuspect {
		t.Fatalf("uid 3 = %+v", got[1])
	}
	if got[2].UID != 2 || got[2].Status != statusOK {
		t.Fatalf("uid 2 = %+v", got[2])
	}
}

func TestRunOnlinePrintsTheRanking(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	err := onlinestat.Write(dir, &onlinestat.Snapshot{Instance: "rexhttp", UpdatedAt: now, Users: []onlinestat.User{
		{Node: "n1", UID: 42, Name: "alice@example.com", Conns: 120, IPs: []onlinestat.IP{{IP: "1.1.1.1", Conns: 120}}},
		{Node: "n1", UID: 7, Conns: 3, IPs: []onlinestat.IP{{IP: "2.2.2.2", Conns: 3}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	saved := onlineOpts
	defer func() { onlineOpts = saved }()
	onlineOpts.dir, onlineOpts.perDevice, onlineOpts.maxDevices, onlineOpts.top = dir, 30, 3, 30

	var out bytes.Buffer
	if err := runOnline(&out, now); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	lines := strings.Split(text, "\n")
	var rows []string
	for _, l := range lines {
		if f := strings.Fields(l); len(f) > 1 && (f[0] == "1" || f[0] == "2") {
			rows = append(rows, l)
		}
	}
	if len(rows) != 2 || !strings.Contains(rows[0], "alice@example.com") || !strings.Contains(rows[0], "可疑") {
		t.Fatalf("unexpected ranking:\n%s", text)
	}
	if !strings.Contains(text, "在线用户: 2") || !strings.Contains(text, "连接总数: 123") {
		t.Fatalf("unexpected summary:\n%s", text)
	}

	out.Reset()
	onlineOpts.uid = 42
	if err := runOnline(&out, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "alice@example.com(uid=42)") || !strings.Contains(out.String(), "1.1.1.1") {
		t.Fatalf("unexpected detail:\n%s", out.String())
	}
}

func TestRunOnlineWithoutSnapshots(t *testing.T) {
	saved := onlineOpts
	defer func() { onlineOpts = saved }()
	onlineOpts.dir = t.TempDir()
	var out bytes.Buffer
	if err := runOnline(&out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "没有可用的在线统计") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}
