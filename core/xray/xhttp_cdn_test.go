package xray

import (
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/conf"
	"github.com/InazumaV/V2bX/limiter"
)

// The client plays a CDN edge: it sends the visitor IP in X-Forwarded-For and
// the Cloudflare marker header, while really connecting from 127.0.0.1.
func xhttpSnapshotIPs(t *testing.T, tag string, trusted []string) []string {
	t.Helper()
	echo := startEcho(t)
	port := freePort(t)
	info := nodeInfoFromPanel(t, "vless", fmt.Sprintf(`{"server_port":%d,"network":"xhttp","network_settings":{"path":"/xh","mode":"auto"},"tls":0,"base_config":{"push_interval":60,"pull_interval":60}}`, port))
	xo := conf.NewXrayOptions()
	xo.TrustedXForwardedFor = trusted
	startV2bXNodeWith(t, tag, info, xo)
	cp := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},"streamSettings":{"network":"xhttp","xhttpSettings":{"path":"/xh","mode":"auto","headers":{"X-Forwarded-For":"203.0.113.9, 10.0.0.1","CF-Connecting-IP":"203.0.113.9"}}}}]}`, dokodemo(cp, echo), port, e2eUUID))

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cp), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	var ips []string
	for _, u := range limiter.OnlineSnapshot("e2e", 1, time.Now()).Users {
		if u.Node == tag {
			for _, ip := range u.IPs {
				ips = append(ips, ip.IP)
			}
		}
	}
	return ips
}

func TestE2EXHTTPBehindCDNUsesTheForwardedClientIP(t *testing.T) {
	ips := xhttpSnapshotIPs(t, "e2e-xhttp-cdn", []string{" CF-Connecting-IP "})
	if len(ips) != 1 || ips[0] != "203.0.113.9" {
		t.Fatalf("online IPs = %v, want [203.0.113.9]", ips)
	}
}

func TestE2EXHTTPIgnoresForwardedForUnlessTrusted(t *testing.T) {
	ips := xhttpSnapshotIPs(t, "e2e-xhttp-direct", nil)
	if len(ips) != 1 || ips[0] != "127.0.0.1" {
		t.Fatalf("online IPs = %v, want [127.0.0.1]", ips)
	}
}
