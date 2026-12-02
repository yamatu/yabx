package xray

import (
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/limiter"
	xlog "github.com/xtls/xray-core/common/log"
)

type accessLogCapture struct {
	mu   sync.Mutex
	msgs []string
}

func (c *accessLogCapture) Handle(msg xlog.Message) {
	if m, ok := msg.(*xlog.AccessMessage); ok {
		c.mu.Lock()
		c.msgs = append(c.msgs, m.String())
		c.mu.Unlock()
	}
}

func (c *accessLogCapture) lines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.msgs...)
}

func TestE2EAccessLogAndSnapshotNameThePanelUser(t *testing.T) {
	const tag = "e2e-access-log"
	echo := startEcho(t)
	port := freePort(t)
	info := nodeInfoFromPanel(t, "vless", fmt.Sprintf(`{"server_port":%d,"network":"tcp","network_settings":{},"tls":0,"base_config":{"push_interval":60,"pull_interval":60}}`, port))
	startV2bXNode(t, tag, info)
	l, err := limiter.GetLimiter(tag)
	if err != nil {
		t.Fatal(err)
	}
	l.UpdateUser(tag, []panel.UserInfo{{Id: 1, Uuid: e2eUUID, Email: "alice@example.com"}}, []panel.UserInfo{{Id: 1, Uuid: e2eUUID}})
	cp := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]}}]}`, dokodemo(cp, echo), port, e2eUUID))

	// Registered after both cores started: their log apps install a handler on start.
	capture := &accessLogCapture{}
	xlog.RegisterHandler(capture)

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cp), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	msg := []byte("ping")
	if _, err := conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, len(msg))); err != nil {
		t.Fatal(err)
	}

	var user *struct{ conns, ips int }
	for _, u := range limiter.OnlineSnapshot("e2e", 1, time.Now()).Users {
		if u.Node == tag && u.UID == 1 {
			user = &struct{ conns, ips int }{u.Conns, len(u.IPs)}
			if u.Name != "alice@example.com" {
				t.Fatalf("snapshot name = %q", u.Name)
			}
		}
	}
	if user == nil || user.conns < 1 || user.ips != 1 {
		t.Fatalf("open connection not in the snapshot: %+v", user)
	}

	var found string
	for _, line := range capture.lines() {
		if strings.Contains(line, "email:") {
			found = line
		}
	}
	if !strings.Contains(found, "email: alice@example.com(uid=1)") {
		t.Fatalf("access log does not name the panel user: %q (all: %q)", found, capture.lines())
	}
	if strings.Contains(found, e2eUUID) {
		t.Fatalf("access log still shows the uuid: %q", found)
	}
}
