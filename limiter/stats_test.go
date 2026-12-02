package limiter

import (
	"testing"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/format"
	"github.com/InazumaV/V2bX/common/onlinestat"
	"github.com/InazumaV/V2bX/conf"
)

func TestUserLabelNamesThePanelUser(t *testing.T) {
	tag := "label-node"
	l := AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{
		{Id: 7, Uuid: "u7", Email: "alice@example.com"},
		{Id: 8, Uuid: "u8"},
	}, nil)
	defer DeleteLimiter(tag)

	cases := map[string]string{
		format.UserTag(tag, "u7"):      "alice@example.com(uid=7)",
		format.UserTag(tag, "u8"):      "uid=8",
		format.UserTag(tag, "missing"): format.UserTag(tag, "missing"),
	}
	for key, want := range cases {
		if got := l.UserLabel(key); got != want {
			t.Errorf("UserLabel(%q) = %q, want %q", key, got, want)
		}
	}

	l.UpdateUser(tag, []panel.UserInfo{{Id: 8, Uuid: "u8", Username: "bob"}}, []panel.UserInfo{{Id: 8, Uuid: "u8"}})
	if got := l.UserLabel(format.UserTag(tag, "u8")); got != "bob(uid=8)" {
		t.Fatalf("label after rename = %q, want bob(uid=8)", got)
	}
}

func snapshotUsers(tag string) map[int]onlinestat.User {
	out := map[int]onlinestat.User{}
	for _, u := range OnlineSnapshot("test", 1, time.Now()).Users {
		if u.Node == tag {
			out[u.UID] = u
		}
	}
	return out
}

func TestOnlineSnapshotCountsConnectionsAndIPsPerUser(t *testing.T) {
	tag := "snapshot-node"
	l := AddLimiter(tag, &conf.LimitConfig{}, []panel.UserInfo{
		{Id: 1, Uuid: "u1", DeviceLimit: 2, Email: "a@x"},
		{Id: 2, Uuid: "u2"},
	}, nil)
	defer DeleteLimiter(tag)
	k1, k2 := format.UserTag(tag, "u1"), format.UserTag(tag, "u2")

	for i := 0; i < 5; i++ {
		l.Online.Add(k1, "1.1.1.1", 1)
	}
	l.Online.Add(k1, "2.2.2.2", 1)
	l.Online.Add(k1, "2.2.2.2", 1)
	l.Online.Add(k2, "3.3.3.3", 2)
	l.Online.Del(k2, "3.3.3.3")

	users := snapshotUsers(tag)
	u1 := users[1]
	if u1.Conns != 7 || len(u1.IPs) != 2 || u1.Name != "a@x" || u1.DeviceLimit != 2 {
		t.Fatalf("uid 1 = %+v", u1)
	}
	if u1.IPs[0] != (onlinestat.IP{IP: "1.1.1.1", Conns: 5}) {
		t.Fatalf("busiest IP first, got %+v", u1.IPs)
	}
	// A device whose connections all closed is still online until the TTL.
	if u2 := users[2]; u2.Conns != 0 || len(u2.IPs) != 1 {
		t.Fatalf("uid 2 = %+v", u2)
	}
}
