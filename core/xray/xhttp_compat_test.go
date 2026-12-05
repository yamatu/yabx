package xray

import (
	"bytes"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/conf"
)

// Xboard sends the node's flow for every transport; a client can not use Vision
// over xhttp, so a server that kept it rejected every TCP request.
func TestE2EVlessXHTTPRealityIgnoresVisionFlow(t *testing.T) {
	echo := startEcho(t)
	target := startTLSTarget(t)
	priv, pub := realityKeys(t)
	port := freePort(t)
	info := nodeInfoFromPanel(t, "vless", fmt.Sprintf(`{"server_port":%d,"network":"xhttp","network_settings":{"path":"/xh","mode":"auto"},"tls":2,"flow":"xtls-rprx-vision","tls_settings":{"server_name":"localhost","dest":%q,"private_key":%q,"short_id":"0123456789abcdef"},"base_config":{"push_interval":60,"pull_interval":60}}`, port, target, priv))
	startV2bXNode(t, "e2e-xhttp-vision", info)
	cp := freePort(t)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},"streamSettings":{"network":"xhttp","xhttpSettings":{"path":"/xh","mode":"auto"},"security":"reality","realitySettings":{"serverName":"localhost","fingerprint":"chrome","publicKey":%q,"shortId":"0123456789abcdef"}}}]}`, dokodemo(cp, echo), port, e2eUUID, pub))
	roundTrip(t, fmt.Sprintf("127.0.0.1:%d", cp))
}

func startUDPEcho(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		b := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			pc.WriteTo(b[:n], addr)
		}
	}()
	return pc.LocalAddr().String()
}

// BlockQUIC only rejects UDP/443: other UDP traffic over xhttp keeps working.
func TestE2EVlessXHTTPUDPWithBlockQUIC(t *testing.T) {
	echo := startUDPEcho(t)
	target := startTLSTarget(t)
	priv, pub := realityKeys(t)
	port := freePort(t)
	info := nodeInfoFromPanel(t, "vless", fmt.Sprintf(`{"server_port":%d,"network":"xhttp","network_settings":{"path":"/xh","mode":"auto"},"tls":2,"tls_settings":{"server_name":"localhost","dest":%q,"private_key":%q,"short_id":"0123456789abcdef"},"base_config":{"push_interval":60,"pull_interval":60}}`, port, target, priv))
	xo := conf.NewXrayOptions()
	xo.BlockQUIC = true
	startV2bXNodeWith(t, "e2e-xhttp-udp", info, xo)
	cp := freePort(t)
	host, p, _ := net.SplitHostPort(echo)
	in := fmt.Sprintf(`{"listen":"127.0.0.1","port":%d,"protocol":"dokodemo-door","settings":{"address":%q,"port":%s,"network":"udp"}}`, cp, host, p)
	startClient(t, fmt.Sprintf(`{"inbounds":[%s],"outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"127.0.0.1","port":%d,"users":[{"id":%q,"encryption":"none"}]}]},"streamSettings":{"network":"xhttp","xhttpSettings":{"path":"/xh","mode":"auto"},"security":"reality","realitySettings":{"serverName":"localhost","fingerprint":"chrome","publicKey":%q,"shortId":"0123456789abcdef"}}}]}`, in, port, e2eUUID, pub))

	conn, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", cp))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	msg := []byte("udp through V2bX")
	got := make([]byte, 64)
	for i := 0; i < 5; i++ {
		if _, err := conn.Write(msg); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, err := conn.Read(got)
		if err == nil {
			if !bytes.Equal(got[:n], msg) {
				t.Fatalf("echo = %q, want %q", got[:n], msg)
			}
			return
		}
	}
	t.Fatal("no UDP echo through the xhttp node")
}

func TestResolveVlessFlow(t *testing.T) {
	priv, _ := realityKeys(t)
	tests := []struct {
		name       string
		network    string
		security   int
		flow       string
		decryption string
		want       string
		dropped    bool
	}{
		{"no flow", "xhttp", panel.Reality, "", "", "", false},
		{"raw reality", "tcp", panel.Reality, "xtls-rprx-vision", "", "xtls-rprx-vision", false},
		{"raw tls", "tcp", panel.Tls, "xtls-rprx-vision", "", "xtls-rprx-vision", false},
		{"default network", "", panel.Reality, "xtls-rprx-vision", "", "xtls-rprx-vision", false},
		{"udp443 variant", "tcp", panel.Reality, "xtls-rprx-vision-udp443", "", "xtls-rprx-vision", false},
		{"xhttp reality", "xhttp", panel.Reality, "xtls-rprx-vision", "", "", true},
		{"ws tls", "ws", panel.Tls, "xtls-rprx-vision", "", "", true},
		{"raw without security", "tcp", 0, "xtls-rprx-vision", "", "", true},
		{"xhttp with encryption", "xhttp", panel.Reality, "xtls-rprx-vision", "mlkem768x25519plus.native.600s." + priv, "xtls-rprx-vision", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info := &panel.NodeInfo{Type: "vless", Security: tt.security, VAllss: &panel.VAllssNode{Network: tt.network, Flow: tt.flow, Decryption: tt.decryption}}
			got, dropped := resolveVlessFlow(info)
			if got != tt.want || dropped != tt.dropped {
				t.Fatalf("resolveVlessFlow() = %q, %v, want %q, %v", got, dropped, tt.want, tt.dropped)
			}
		})
	}
}

func TestBuildInboundSkipsFallbacksWithDecryption(t *testing.T) {
	priv, _ := realityKeys(t)
	node := vlessNode("tcp", `{}`)
	node.VAllss.Decryption = "mlkem768x25519plus.native.600s." + priv
	options := &conf.Options{ListenIP: "0.0.0.0", XrayOptions: conf.NewXrayOptions()}
	options.XrayOptions.EnableFallback = true
	options.XrayOptions.FallBackConfigs = []conf.FallBackConfigForXray{{Dest: "80"}}
	if _, err := buildInbound(options, node, "test"); err != nil {
		t.Fatalf("buildInbound() error = %v", err)
	}
}

func TestBuildInboundDropsHostFromXHTTPHeaders(t *testing.T) {
	settings := `{"path":"/x","headers":{"Host":"a.example","X-A":"1"},"extra":{"headers":[{"name":"host","value":"b.example"}],"downloadSettings":{"network":"xhttp","xhttpSettings":{"path":"/x","headers":{"HOST":"c.example"}}}}}`
	options := &conf.Options{ListenIP: "0.0.0.0", XrayOptions: conf.NewXrayOptions()}
	if _, err := buildInbound(options, vlessNode("xhttp", settings), "test"); err != nil {
		t.Fatalf("buildInbound() error = %v", err)
	}
}
