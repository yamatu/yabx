package xray

import (
	"testing"

	"github.com/InazumaV/V2bX/api/panel"
	conf2 "github.com/InazumaV/V2bX/conf"
	"github.com/xtls/xray-core/app/proxyman"
	"github.com/xtls/xray-core/transport/internet"
)

func vlessNode(network, settings string) *panel.NodeInfo {
	common := &panel.CommonNode{ServerPort: 42643}
	return &panel.NodeInfo{
		Type:   "vless",
		Common: common,
		VAllss: &panel.VAllssNode{
			CommonNode:      *common,
			Network:         network,
			NetworkSettings: []byte(settings),
		},
	}
}

func builtSocketSettings(t *testing.T, options *conf2.Options, node *panel.NodeInfo) *internet.SocketConfig {
	t.Helper()
	cfg, err := buildInbound(options, node, "test")
	if err != nil {
		t.Fatalf("buildInbound() error = %v", err)
	}
	inst, err := cfg.ReceiverSettings.GetInstance()
	if err != nil {
		t.Fatalf("receiver settings: %v", err)
	}
	stream := inst.(*proxyman.ReceiverConfig).StreamSettings
	if stream == nil {
		t.Fatal("stream settings not set")
	}
	return stream.SocketSettings
}

func TestBuildInboundEnablesTCPKeepAliveOnEveryTransport(t *testing.T) {
	common := &panel.CommonNode{ServerPort: 42643}
	nodes := map[string]*panel.NodeInfo{
		"vless xhttp":       vlessNode("xhttp", `{"path":"/x","mode":"auto"}`),
		"vless tcp":         vlessNode("tcp", `{}`),
		"vless ws":          vlessNode("ws", `{"path":"/ws"}`),
		"vless grpc":        vlessNode("grpc", `{"serviceName":"g"}`),
		"vless httpupgrade": vlessNode("httpupgrade", `{"path":"/u"}`),
		"trojan ws": {
			Type:   "trojan",
			Common: common,
			Trojan: &panel.TrojanNode{CommonNode: *common, Network: "ws", NetworkSettings: []byte(`{"path":"/t"}`)},
		},
		"shadowsocks": {
			Type:        "shadowsocks",
			Common:      common,
			Shadowsocks: &panel.ShadowsocksNode{CommonNode: *common, Cipher: "aes-128-gcm"},
		},
	}
	for name, node := range nodes {
		t.Run(name, func(t *testing.T) {
			options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
			ss := builtSocketSettings(t, options, node)
			if ss == nil {
				t.Fatal("sockopt not set, keepalive stays off")
			}
			if ss.TcpKeepAliveIdle != 300 || ss.TcpKeepAliveInterval != 30 {
				t.Fatalf("keepalive idle/interval = %d/%d, want 300/30", ss.TcpKeepAliveIdle, ss.TcpKeepAliveInterval)
			}
		})
	}
}

func TestBuildInboundKeepsProxyProtocolAndTFOWithKeepAlive(t *testing.T) {
	options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
	options.XrayOptions.EnableProxyProtocol = true
	options.XrayOptions.EnableTFO = true
	ss := builtSocketSettings(t, options, vlessNode("xhttp", `{"path":"/x"}`))
	if !ss.AcceptProxyProtocol || ss.Tfo <= 0 {
		t.Fatalf("proxy protocol/TFO lost: %+v", ss)
	}
	if ss.TcpKeepAliveIdle != 300 {
		t.Fatalf("keepalive idle = %d, want 300", ss.TcpKeepAliveIdle)
	}
}

func TestBuildInboundTCPKeepAliveCanBeDisabled(t *testing.T) {
	for _, idle := range []int32{0, -1} {
		options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
		options.XrayOptions.TCPKeepAliveIdle = idle
		options.XrayOptions.TCPKeepAliveInterval = -1
		ss := builtSocketSettings(t, options, vlessNode("tcp", `{}`))
		if ss != nil && (ss.TcpKeepAliveIdle != 0 || ss.TcpKeepAliveInterval != 0) {
			t.Fatalf("idle %d: keepalive idle/interval = %d/%d, want unset", idle, ss.TcpKeepAliveIdle, ss.TcpKeepAliveInterval)
		}
	}
}

func TestBuildInboundTCPKeepAliveWithoutIntervalUsesKernelDefault(t *testing.T) {
	options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
	options.XrayOptions.TCPKeepAliveInterval = -1
	ss := builtSocketSettings(t, options, vlessNode("tcp", `{}`))
	if ss.TcpKeepAliveIdle != 300 || ss.TcpKeepAliveInterval != 0 {
		t.Fatalf("keepalive idle/interval = %d/%d, want 300/0", ss.TcpKeepAliveIdle, ss.TcpKeepAliveInterval)
	}
}

func TestXrayOptionsReadTCPKeepAliveFromTheNode(t *testing.T) {
	var o conf2.Options
	if err := o.UnmarshalJSON([]byte(`{"Core":"xray","TCPKeepAliveIdle":120,"TCPKeepAliveInterval":10}`)); err != nil {
		t.Fatal(err)
	}
	if o.XrayOptions.TCPKeepAliveIdle != 120 || o.XrayOptions.TCPKeepAliveInterval != 10 {
		t.Fatalf("got %d/%d, want 120/10", o.XrayOptions.TCPKeepAliveIdle, o.XrayOptions.TCPKeepAliveInterval)
	}
	o = conf2.Options{}
	if err := o.UnmarshalJSON([]byte(`{"Core":"xray"}`)); err != nil {
		t.Fatal(err)
	}
	if o.XrayOptions.TCPKeepAliveIdle != 300 || o.XrayOptions.TCPKeepAliveInterval != 30 {
		t.Fatalf("defaults %d/%d, want 300/30", o.XrayOptions.TCPKeepAliveIdle, o.XrayOptions.TCPKeepAliveInterval)
	}
}

func TestBuildInboundWithoutNetworkSettings(t *testing.T) {
	for _, network := range []string{"xhttp", "tcp", "ws", "grpc", "httpupgrade"} {
		t.Run(network, func(t *testing.T) {
			options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
			ss := builtSocketSettings(t, options, vlessNode(network, ""))
			if ss == nil || ss.TcpKeepAliveIdle != 300 {
				t.Fatalf("sockopt = %+v", ss)
			}
		})
	}
}

func TestBuildInboundTrustedXForwardedFor(t *testing.T) {
	options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
	options.XrayOptions.TrustedXForwardedFor = []string{" CF-Connecting-IP ", "", "X-Real-IP"}
	ss := builtSocketSettings(t, options, vlessNode("xhttp", `{"path":"/x"}`))
	if got := ss.TrustedXForwardedFor; len(got) != 2 || got[0] != "CF-Connecting-IP" || got[1] != "X-Real-IP" {
		t.Fatalf("trustedXForwardedFor = %q", got)
	}

	options.XrayOptions.TrustedXForwardedFor = nil
	if ss := builtSocketSettings(t, options, vlessNode("xhttp", `{"path":"/x"}`)); len(ss.TrustedXForwardedFor) != 0 {
		t.Fatalf("trusted headers without config: %q", ss.TrustedXForwardedFor)
	}
}

func TestBuildTrojanInboundWithoutNetworkSettings(t *testing.T) {
	common := &panel.CommonNode{ServerPort: 42643}
	node := &panel.NodeInfo{Type: "trojan", Common: common, Trojan: &panel.TrojanNode{CommonNode: *common, Network: "ws"}}
	options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
	if ss := builtSocketSettings(t, options, node); ss == nil || ss.TcpKeepAliveIdle != 300 {
		t.Fatalf("sockopt = %+v", ss)
	}
}
