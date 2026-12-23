package xray

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/urconfig"
	"github.com/InazumaV/V2bX/conf"
	vCore "github.com/InazumaV/V2bX/core"
	"github.com/InazumaV/V2bX/limiter"
)

type socksHit struct {
	user   string
	pass   string
	target string
}

// startMockSocks5 starts a minimal RFC1928/1929 SOCKS5 server that records
// credentials + target and relays every accepted connection to backendAddr.
func startMockSocks5(t *testing.T, wantPass, backendAddr string) (addr string, getHits func() []socksHit) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	var mu sync.Mutex
	var hits []socksHit

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

				var hdr [2]byte
				if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 5 {
					return
				}
				methods := make([]byte, hdr[1])
				if _, err := io.ReadFull(conn, methods); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 2})

				var upHdr [2]byte
				if _, err := io.ReadFull(conn, upHdr[:]); err != nil {
					return
				}
				user := make([]byte, upHdr[1])
				if _, err := io.ReadFull(conn, user); err != nil {
					return
				}
				var pLen [1]byte
				if _, err := io.ReadFull(conn, pLen[:]); err != nil {
					return
				}
				pass := make([]byte, pLen[0])
				if _, err := io.ReadFull(conn, pass); err != nil {
					return
				}
				if string(pass) != wantPass {
					_, _ = conn.Write([]byte{1, 1})
					return
				}
				_, _ = conn.Write([]byte{1, 0})

				var req [4]byte
				if _, err := io.ReadFull(conn, req[:]); err != nil || req[1] != 1 {
					return
				}
				var host string
				switch req[3] {
				case 1:
					var ip [4]byte
					_, _ = io.ReadFull(conn, ip[:])
					host = net.IP(ip[:]).String()
				case 3:
					var dLen [1]byte
					_, _ = io.ReadFull(conn, dLen[:])
					dom := make([]byte, dLen[0])
					_, _ = io.ReadFull(conn, dom)
					host = string(dom)
				case 4:
					var ip [16]byte
					_, _ = io.ReadFull(conn, ip[:])
					host = net.IP(ip[:]).String()
				default:
					return
				}
				var pBuf [2]byte
				_, _ = io.ReadFull(conn, pBuf[:])
				port := binary.BigEndian.Uint16(pBuf[:])
				target := net.JoinHostPort(host, strconv.Itoa(int(port)))

				mu.Lock()
				hits = append(hits, socksHit{user: string(user), pass: string(pass), target: target})
				mu.Unlock()

				up, err := net.DialTimeout("tcp", backendAddr, 3*time.Second)
				if err != nil {
					_, _ = conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				_ = conn.SetDeadline(time.Time{})

				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()

	return ln.Addr().String(), func() []socksHit {
		mu.Lock()
		defer mu.Unlock()
		cp := make([]socksHit, len(hits))
		copy(cp, hits)
		return cp
	}
}

func startTaggedEcho(t *testing.T, prefix string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 128)
				n, err := conn.Read(buf)
				if err != nil || n == 0 {
					return
				}
				_, _ = conn.Write(append([]byte(prefix), buf[:n]...))
			}(c)
		}
	}()
	return ln.Addr().String()
}

func roundTripTagged(t *testing.T, addr, payload string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(8 * time.Second))
	if _, err := c.Write([]byte(payload)); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := io.ReadAll(c)
	if err != nil && len(got) == 0 {
		t.Fatalf("read: %v", err)
	}
	return string(got)
}

func TestE2EXrayResidentialAllAndDomains(t *testing.T) {
	directBackend := startTaggedEcho(t, "DIRECT:")
	resBackend := startTaggedEcho(t, "RES:")
	socksAddr, getHits := startMockSocks5(t, "e2e-secret", resBackend)

	urDir := t.TempDir()
	t.Setenv(urconfig.EnvURDir, urDir)

	if err := urconfig.SaveRuntime(urDir, &urconfig.RuntimeConfig{
		SocksAddr: socksAddr,
		SocksPass: "e2e-secret",
	}); err != nil {
		t.Fatal(err)
	}

	bf := &urconfig.BindingsFile{
		DefaultDomains: []string{"openai.com"},
		Nodes: map[string]*urconfig.NodeBinding{
			"node-all": {
				Enable:     true,
				LineID:     "us-1",
				Mode:       urconfig.ModeAll,
				FailClosed: true,
				BlockQUIC:  true,
				BlockUDP:   true,
			},
			"node-split": {
				Enable:     true,
				LineID:     "jp-1",
				Mode:       urconfig.ModeDomains,
				Domains:    []string{"openai.com"},
				FailClosed: true,
				BlockQUIC:  true,
			},
		},
	}
	if err := urconfig.SaveBindings(urDir, bf); err != nil {
		t.Fatal(err)
	}

	// Build route.json + custom_outbound.json mimicking V2bX's shipped config:
	// explicit block rule + catch-all IPv4_out rule.
	cfgDir := t.TempDir()
	routeFile := filepath.Join(cfgDir, "route.json")
	outFile := filepath.Join(cfgDir, "custom_outbound.json")
	if err := os.WriteFile(routeFile, []byte(`{
		"domainStrategy": "AsIs",
		"rules": [
			{"type": "field", "domain": ["full:blocked.test"], "outboundTag": "block"},
			{"type": "field", "network": "udp,tcp", "outboundTag": "IPv4_out"}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outFile, []byte(`[
		{"tag": "IPv4_out", "protocol": "freedom", "settings": {"finalRules":[{"action":"allow","ip":["127.0.0.0/8"]}]}},
		{"tag": "block", "protocol": "blackhole"}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}

	xc := conf.NewXrayConfig()
	xc.AssetPath = cfgDir
	xc.RouteConfigPath = routeFile
	xc.OutboundConfigPath = outFile
	c, err := New(&conf.CoreConfig{Type: "xray", XrayConfig: xc})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })

	addNode := func(tag string) int {
		port := freePort(t)
		info := nodeInfoFromPanel(t, "vmess", fmt.Sprintf(`{"server_port":%d,"network":"tcp","network_settings":{},"tls":0,"base_config":{"push_interval":60,"pull_interval":60}}`, port))
		users := []panel.UserInfo{{Id: 1, Uuid: e2eUUID}}
		limiter.AddLimiter(tag, &conf.LimitConfig{}, users, nil)
		opt := &conf.Options{ListenIP: "127.0.0.1", XrayOptions: conf.NewXrayOptions(), CertConfig: &conf.CertConfig{CertMode: "none"}}
		if err := c.AddNode(tag, info, opt); err != nil {
			t.Fatalf("AddNode(%s): %v", tag, err)
		}
		if _, err := c.AddUsers(&vCore.AddUsersParams{Tag: tag, Users: users, NodeInfo: info}); err != nil {
			t.Fatalf("AddUsers(%s): %v", tag, err)
		}
		return port
	}

	portAll := addNode("node-all")
	portSplit := addNode("node-split")

	// 1. node-all -> arbitrary domain must go via SOCKS5 user=us-1 even with catch-all IPv4_out rule.
	cpAll := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vmess","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"security":"auto"}]}]}}]}`,
		dokodemo(cpAll, "example.org:80"), portAll, e2eUUID))
	if got := roundTripTagged(t, fmt.Sprintf("127.0.0.1:%d", cpAll), "ping-all"); got != "RES:ping-all" {
		t.Fatalf("node-all got %q, want RES:ping-all", got)
	}

	// 2. node-all -> blocked.test must still be dropped by route.json block rule.
	cpBlocked := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vmess","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"security":"auto"}]}]}}]}`,
		dokodemo(cpBlocked, "blocked.test:80"), portAll, e2eUUID))
	connB, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", cpBlocked), 3*time.Second)
	if err == nil {
		_ = connB.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = connB.Write([]byte("should-block"))
		buf, _ := io.ReadAll(connB)
		_ = connB.Close()
		if bytes.Contains(buf, []byte("RES:")) || bytes.Contains(buf, []byte("DIRECT:")) {
			t.Fatalf("blocked.test leaked through: %q", string(buf))
		}
	}

	// 3. node-split -> api.openai.com must go via SOCKS5 user=jp-1.
	cpSplitRes := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vmess","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"security":"auto"}]}]}}]}`,
		dokodemo(cpSplitRes, "api.openai.com:443"), portSplit, e2eUUID))
	if got := roundTripTagged(t, fmt.Sprintf("127.0.0.1:%d", cpSplitRes), "ping-ai"); got != "RES:ping-ai" {
		t.Fatalf("node-split openai.com got %q, want RES:ping-ai", got)
	}

	// 4. node-split -> unmatched target (directBackend) must stay direct!
	cpSplitDirect := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vmess","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"security":"auto"}]}]}}]}`,
		dokodemo(cpSplitDirect, directBackend), portSplit, e2eUUID))
	if got := roundTripTagged(t, fmt.Sprintf("127.0.0.1:%d", cpSplitDirect), "ping-direct"); got != "DIRECT:ping-direct" {
		t.Fatalf("node-split unmatched got %q, want DIRECT:ping-direct", got)
	}

	// Verify exact SOCKS5 hits.
	hits := getHits()
	if len(hits) != 2 {
		t.Fatalf("socks5 hits = %+v, want exactly 2 hits (us-1 and jp-1)", hits)
	}
	if hits[0].user != "us-1" || hits[0].target != "example.org:80" {
		t.Fatalf("hit[0] = %+v, want user=us-1 target=example.org:80", hits[0])
	}
	if hits[1].user != "jp-1" || hits[1].target != "api.openai.com:443" {
		t.Fatalf("hit[1] = %+v, want user=jp-1 target=api.openai.com:443", hits[1])
	}
}
