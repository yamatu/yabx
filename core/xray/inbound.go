package xray

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	stdnet "net"
	"strings"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/conf"
	"github.com/goccy/go-json"
	log "github.com/sirupsen/logrus"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/core"
	coreConf "github.com/xtls/xray-core/infra/conf"
)

// BuildInbound build Inbound config for different protocol
func buildInbound(option *conf.Options, nodeInfo *panel.NodeInfo, tag string) (*core.InboundHandlerConfig, error) {
	in := &coreConf.InboundDetourConfig{}
	var err error
	var network string
	switch nodeInfo.Type {
	case "vmess", "vless":
		err = buildV2ray(option, nodeInfo, in)
		network = nodeInfo.VAllss.Network
		if nodeInfo.Type == "vless" {
			if _, dropped := resolveVlessFlow(nodeInfo); dropped {
				log.WithField("tag", tag).Warnf("flow %q is ignored: Vision only works on raw TCP with TLS/REALITY or with VLESS encryption, not on %q", nodeInfo.VAllss.Flow, network)
			}
		}
	case "trojan":
		err = buildTrojan(option, nodeInfo, in)
		if nodeInfo.Trojan.Network != "" {
			network = nodeInfo.Trojan.Network
		} else {
			network = "tcp"
		}
	case "shadowsocks":
		err = buildShadowsocks(option, nodeInfo, in)
		network = "tcp"
	default:
		return nil, fmt.Errorf("unsupported node type: %s, Only support: V2ray, Trojan, Shadowsocks", nodeInfo.Type)
	}
	if err != nil {
		return nil, err
	}
	// Set network protocol
	// Set server port
	in.PortList = &coreConf.PortList{
		Range: []coreConf.PortRange{
			{
				From: uint32(nodeInfo.Common.ServerPort),
				To:   uint32(nodeInfo.Common.ServerPort),
			}},
	}
	// Set Listen IP address
	ipAddress := net.ParseAddress(option.ListenIP)
	in.ListenOn = &coreConf.Address{Address: ipAddress}
	// Set SniffingConfig
	sniffingConfig := &coreConf.SniffingConfig{
		Enabled:      true,
		DestOverride: coreConf.StringList{"http", "tls"},
	}
	if option.XrayOptions.DisableSniffing {
		sniffingConfig.Enabled = false
	}
	in.SniffingConfig = sniffingConfig
	switch network {
	case "tcp":
		if in.StreamSetting.TCPSettings != nil {
			in.StreamSetting.TCPSettings.AcceptProxyProtocol = option.XrayOptions.EnableProxyProtocol
		} else {
			tcpSetting := &coreConf.TCPConfig{
				AcceptProxyProtocol: option.XrayOptions.EnableProxyProtocol,
			} //Enable proxy protocol
			in.StreamSetting.TCPSettings = tcpSetting
		}
	case "ws":
		if in.StreamSetting.WSSettings != nil {
			in.StreamSetting.WSSettings.AcceptProxyProtocol = option.XrayOptions.EnableProxyProtocol
		} else {
			in.StreamSetting.WSSettings = &coreConf.WebSocketConfig{
				AcceptProxyProtocol: option.XrayOptions.EnableProxyProtocol,
			} //Enable proxy protocol
		}
	default:
		socketConfig := &coreConf.SocketConfig{
			AcceptProxyProtocol: option.XrayOptions.EnableProxyProtocol,
			TFO:                 option.XrayOptions.EnableTFO,
		} //Enable proxy protocol
		in.StreamSetting.SocketSettings = socketConfig
	}
	applyInboundSockopt(in.StreamSetting, option.XrayOptions)
	// Set TLS or Reality settings
	switch nodeInfo.Security {
	case panel.Tls:
		// Normal tls
		if option.CertConfig == nil {
			return nil, errors.New("the CertConfig is not vail")
		}
		switch option.CertConfig.CertMode {
		case "none", "":
			break // disable
		default:
			in.StreamSetting.Security = "tls"
			in.StreamSetting.TLSSettings = &coreConf.TLSConfig{
				Certs: []*coreConf.TLSCertConfig{
					{
						CertFile:     option.CertConfig.CertFile,
						KeyFile:      option.CertConfig.KeyFile,
						OcspStapling: 3600,
					},
				},
				RejectUnknownSNI: option.CertConfig.RejectUnknownSni,
			}
			if echServerKeys := getInboundECHServerKeys(nodeInfo); echServerKeys != "" {
				in.StreamSetting.TLSSettings.ECHServerKeys = echServerKeys
			}
		}
	case panel.Reality:
		// Reality
		in.StreamSetting.Security = "reality"
		v := nodeInfo.VAllss
		dest := strings.TrimSpace(v.TlsSettings.Dest)
		serverName := strings.TrimSpace(v.TlsSettings.ServerName)
		serverPort := strings.TrimSpace(v.TlsSettings.ServerPort)
		if serverPort == "" {
			serverPort = "443"
		}
		if dest == "" {
			dest = serverName
		}
		if dest == "" {
			return nil, errors.New("reality 配置缺少目标域名")
		}
		if !strings.HasPrefix(dest, "/") && !strings.HasPrefix(dest, "@") {
			if _, _, err := stdnet.SplitHostPort(dest); err != nil {
				dest = stdnet.JoinHostPort(dest, serverPort)
			}
		}
		xver := v.TlsSettings.Xver
		if xver == 0 {
			xver = v.RealityConfig.Xver
		}
		d, err := json.Marshal(dest)
		if err != nil {
			return nil, fmt.Errorf("marshal reality dest error: %s", err)
		}
		serverNames := splitAndFilter(serverName)
		if len(serverNames) == 0 && !strings.HasPrefix(dest, "/") && !strings.HasPrefix(dest, "@") {
			if host, _, err := stdnet.SplitHostPort(dest); err == nil {
				serverNames = []string{host}
			}
		}
		if len(serverNames) == 0 {
			return nil, errors.New("reality 配置缺少 server_name")
		}
		shortIDs := splitAndFilter(v.TlsSettings.ShortId)
		if len(shortIDs) == 0 {
			return nil, errors.New("reality 配置缺少 short_id")
		}
		mtd, _ := time.ParseDuration(v.RealityConfig.MaxTimeDiff)
		in.StreamSetting.REALITYSettings = &coreConf.REALITYConfig{
			Dest:         d,
			Xver:         xver,
			ServerNames:  serverNames,
			PrivateKey:   v.TlsSettings.PrivateKey,
			MinClientVer: v.RealityConfig.MinClientVer,
			MaxClientVer: v.RealityConfig.MaxClientVer,
			MaxTimeDiff:  uint64(mtd.Microseconds()),
			ShortIds:     shortIDs,
		}
	default:
		break
	}
	in.Tag = tag
	return in.Build()
}

// applyInboundSockopt sets the node options that live in sockopt, which the
// panel never sends.
func applyInboundSockopt(stream *coreConf.StreamConfig, options *conf.XrayOptions) {
	if stream == nil || options == nil {
		return
	}
	socket := func() *coreConf.SocketConfig {
		if stream.SocketSettings == nil {
			stream.SocketSettings = &coreConf.SocketConfig{}
		}
		return stream.SocketSettings
	}
	// xray-core leaves keepalive off, and it is the only thing that notices a
	// peer that vanished without FIN/RST on an otherwise idle TCP/HTTP2 conn.
	if options.TCPKeepAliveIdle > 0 {
		socket().TCPKeepAliveIdle = options.TCPKeepAliveIdle
		// A negative interval next to a positive idle is rejected by xray, so a
		// non-positive one keeps the kernel's tcp_keepalive_intvl instead.
		if options.TCPKeepAliveInterval > 0 {
			socket().TCPKeepAliveInterval = options.TCPKeepAliveInterval
		}
	}
	// Behind a CDN the peer is the CDN edge; xhttp/ws/httpupgrade/grpc only take
	// the client IP from X-Forwarded-For when one of these headers is present.
	if headers := trustedForwardHeaders(options.TrustedXForwardedFor); len(headers) > 0 {
		socket().TrustedXForwardedFor = headers
	}
}

func trustedForwardHeaders(in []string) []string {
	var out []string
	for _, h := range in {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func buildV2ray(config *conf.Options, nodeInfo *panel.NodeInfo, inbound *coreConf.InboundDetourConfig) error {
	v := nodeInfo.VAllss
	if nodeInfo.Type == "vless" {
		decryption := resolveVlessInboundDecryption(v)
		if decryption == "" {
			decryption = "none"
		}
		//Set vless
		inbound.Protocol = "vless"
		fallback := config.XrayOptions.EnableFallback
		if fallback && decryption != "none" {
			// xray refuses to start a VLESS inbound with both.
			log.Warn("EnableFallback is ignored: xray can not use fallbacks together with VLESS decryption")
			fallback = false
		}
		if fallback {
			// Set fallback
			fallbackConfigs, err := buildVlessFallbacks(config.XrayOptions.FallBackConfigs)
			if err != nil {
				return err
			}
			s, err := json.Marshal(&coreConf.VLessInboundConfig{
				Decryption: decryption,
				Fallbacks:  fallbackConfigs,
			})
			if err != nil {
				return fmt.Errorf("marshal vless fallback config error: %s", err)
			}
			inbound.Settings = (*json.RawMessage)(&s)
		} else {
			var err error
			s, err := json.Marshal(&coreConf.VLessInboundConfig{
				Decryption: decryption,
			})
			if err != nil {
				return fmt.Errorf("marshal vless config error: %s", err)
			}
			inbound.Settings = (*json.RawMessage)(&s)
		}
	} else {
		// Set vmess
		inbound.Protocol = "vmess"
		var err error
		s, err := json.Marshal(&coreConf.VMessInboundConfig{})
		if err != nil {
			return fmt.Errorf("marshal vmess settings error: %s", err)
		}
		inbound.Settings = (*json.RawMessage)(&s)
	}
	t := coreConf.TransportProtocol(v.Network)
	inbound.StreamSetting = &coreConf.StreamConfig{Network: &t}
	// A panel may omit network_settings; the transport defaults apply then.
	if len(v.NetworkSettings) == 0 {
		return nil
	}
	switch v.Network {
	case "tcp":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.TCPSettings)
		if err != nil {
			return fmt.Errorf("unmarshal tcp settings error: %s", err)
		}
	case "ws":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.WSSettings)
		if err != nil {
			return fmt.Errorf("unmarshal ws settings error: %s", err)
		}
	case "grpc":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.GRPCSettings)
		if err != nil {
			return fmt.Errorf("unmarshal grpc settings error: %s", err)
		}
	case "httpupgrade":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.HTTPUPGRADESettings)
		if err != nil {
			return fmt.Errorf("unmarshal httpupgrade settings error: %s", err)
		}
	case "splithttp", "xhttp":
		normalized := normalizeXHTTPSettings(v.NetworkSettings)
		err := json.Unmarshal(normalized, &inbound.StreamSetting.SplitHTTPSettings)
		if err != nil {
			return fmt.Errorf("unmarshal xhttp settings error: %s", err)
		}
	default:
		return errors.New("the network type is not vail")
	}
	return nil
}

func getInboundECHSettings(nodeInfo *panel.NodeInfo) panel.ECHSettings {
	if nodeInfo == nil {
		return panel.ECHSettings{}
	}
	switch nodeInfo.Type {
	case "vmess", "vless":
		if nodeInfo.VAllss != nil {
			return nodeInfo.VAllss.TlsSettings.ECH
		}
	case "trojan":
		if nodeInfo.Trojan != nil {
			return nodeInfo.Trojan.TlsSettings.ECH
		}
	}
	return panel.ECHSettings{}
}

func getInboundECHServerKeys(nodeInfo *panel.NodeInfo) string {
	ech := getInboundECHSettings(nodeInfo)
	if !ech.Enabled {
		return ""
	}
	if serverKeys := strings.TrimSpace(ech.ServerKeys); serverKeys != "" {
		return serverKeys
	}
	return strings.TrimSpace(ech.PrivateKey)
}

func buildTrojan(config *conf.Options, nodeInfo *panel.NodeInfo, inbound *coreConf.InboundDetourConfig) error {
	inbound.Protocol = "trojan"
	v := nodeInfo.Trojan
	if config.XrayOptions.EnableFallback {
		// Set fallback
		fallbackConfigs, err := buildTrojanFallbacks(config.XrayOptions.FallBackConfigs)
		if err != nil {
			return err
		}
		s, err := json.Marshal(&coreConf.TrojanServerConfig{
			Fallbacks: fallbackConfigs,
		})
		inbound.Settings = (*json.RawMessage)(&s)
		if err != nil {
			return fmt.Errorf("marshal trojan fallback config error: %s", err)
		}
	} else {
		s := []byte("{}")
		inbound.Settings = (*json.RawMessage)(&s)
	}
	network := v.Network
	if network == "" {
		network = "tcp"
	}
	t := coreConf.TransportProtocol(network)
	inbound.StreamSetting = &coreConf.StreamConfig{Network: &t}
	if len(v.NetworkSettings) == 0 {
		return nil
	}
	switch network {
	case "tcp":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.TCPSettings)
		if err != nil {
			return fmt.Errorf("unmarshal tcp settings error: %s", err)
		}
	case "ws":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.WSSettings)
		if err != nil {
			return fmt.Errorf("unmarshal ws settings error: %s", err)
		}
	case "grpc":
		err := json.Unmarshal(v.NetworkSettings, &inbound.StreamSetting.GRPCSettings)
		if err != nil {
			return fmt.Errorf("unmarshal grpc settings error: %s", err)
		}
	default:
		return errors.New("the network type is not vail")
	}
	return nil
}

// splitAndFilter 用于解析逗号或空白分隔的字符串，过滤空元素
func splitAndFilter(input string) []string {
	if input == "" {
		return nil
	}
	parts := strings.FieldsFunc(input, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func normalizeXHTTPSettings(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}

	var payload interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw
	}

	payload = normalizeXHTTPValue(payload)
	payload = normalizeXHTTPModeCompat(payload)

	normalized, err := json.Marshal(payload)
	if err != nil {
		return raw
	}
	return normalized
}

func normalizeXHTTPModeCompat(v interface{}) interface{} {
	obj, ok := v.(map[string]interface{})
	if !ok {
		return v
	}

	mode, _ := obj["mode"].(string)
	if strings.EqualFold(strings.TrimSpace(mode), "stream-one") {
		// Xray core does not allow downloadSettings in stream-one mode.
		// For compatibility with panel templates, silently drop it.
		delete(obj, "downloadSettings")
		if extraAny, ok := obj["extra"]; ok {
			if extra, ok := extraAny.(map[string]interface{}); ok {
				delete(extra, "downloadSettings")
				obj["extra"] = extra
			}
		}
	}

	return obj
}

func normalizeXHTTPValue(v interface{}) interface{} {
	switch t := v.(type) {
	case map[string]interface{}:
		for k, child := range t {
			t[k] = normalizeXHTTPValue(child)
			switch strings.ToLower(k) {
			case "headers":
				if arr, ok := t[k].([]interface{}); ok {
					t[k] = headersArrayToMap(arr)
				}
				dropHostHeader(t[k])
			case "sockopt", "tlssettings", "xhttpsettings", "downloadsettings", "xmux":
				if _, ok := t[k].([]interface{}); ok {
					t[k] = map[string]interface{}{}
				}
			}
		}
		return t
	case []interface{}:
		for i := range t {
			t[i] = normalizeXHTTPValue(t[i])
		}
		return t
	default:
		return t
	}
}

// dropHostHeader removes Host from xhttp headers: xray refuses to build such a
// config, so the node would not start. It is not moved to "host" because the
// server then rejects (404) every client that sends a different Host.
func dropHostHeader(headers interface{}) {
	m, ok := headers.(map[string]interface{})
	if !ok {
		return
	}
	for k := range m {
		if strings.EqualFold(strings.TrimSpace(k), "host") {
			log.Warnf("xhttp headers can not contain %q, it is ignored; use the host field of the transport instead", k)
			delete(m, k)
		}
	}
}

func headersArrayToMap(arr []interface{}) map[string]interface{} {
	headers := make(map[string]interface{})
	for _, item := range arr {
		switch h := item.(type) {
		case map[string]interface{}:
			k := pickHeaderString(h, "name", "key", "header")
			if k == "" {
				continue
			}
			headers[k] = pickHeaderString(h, "value", "val", "v")
		case string:
			k, val, ok := strings.Cut(h, ":")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			headers[k] = strings.TrimSpace(val)
		}
	}
	return headers
}

func pickHeaderString(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			s, ok := v.(string)
			if ok {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func buildShadowsocks(config *conf.Options, nodeInfo *panel.NodeInfo, inbound *coreConf.InboundDetourConfig) error {
	inbound.Protocol = "shadowsocks"
	s := nodeInfo.Shadowsocks
	settings := &coreConf.ShadowsocksServerConfig{
		Cipher: s.Cipher,
	}
	p := make([]byte, 32)
	_, err := rand.Read(p)
	if err != nil {
		return fmt.Errorf("generate random password error: %s", err)
	}
	randomPasswd := hex.EncodeToString(p)
	cipher := s.Cipher
	if s.ServerKey != "" {
		settings.Password = s.ServerKey
		// xray rejects a 2022 user key that is not exactly the cipher's key size.
		randomPasswd = base64.StdEncoding.EncodeToString(p[:ss2022KeyLength(s.Cipher)])
		cipher = ""
	}
	defaultSSuser := &coreConf.ShadowsocksUserConfig{
		Cipher:   cipher,
		Password: randomPasswd,
	}
	settings.Users = append(settings.Users, defaultSSuser)
	settings.NetworkList = &coreConf.NetworkList{"tcp", "udp"}
	t := coreConf.TransportProtocol("tcp")
	inbound.StreamSetting = &coreConf.StreamConfig{Network: &t}
	sets, err := json.Marshal(settings)
	inbound.Settings = (*json.RawMessage)(&sets)
	if err != nil {
		return fmt.Errorf("marshal shadowsocks settings error: %s", err)
	}
	return nil
}

func buildVlessFallbacks(fallbackConfigs []conf.FallBackConfigForXray) ([]*coreConf.VLessInboundFallback, error) {
	if fallbackConfigs == nil {
		return nil, fmt.Errorf("you must provide FallBackConfigs")
	}
	vlessFallBacks := make([]*coreConf.VLessInboundFallback, len(fallbackConfigs))
	for i, c := range fallbackConfigs {
		if c.Dest == "" {
			return nil, fmt.Errorf("dest is required for fallback fialed")
		}
		var dest json.RawMessage
		dest, err := json.Marshal(c.Dest)
		if err != nil {
			return nil, fmt.Errorf("marshal dest %s config fialed: %s", dest, err)
		}
		vlessFallBacks[i] = &coreConf.VLessInboundFallback{
			Name: c.SNI,
			Alpn: c.Alpn,
			Path: c.Path,
			Dest: dest,
			Xver: c.ProxyProtocolVer,
		}
	}
	return vlessFallBacks, nil
}

func buildTrojanFallbacks(fallbackConfigs []conf.FallBackConfigForXray) ([]*coreConf.TrojanInboundFallback, error) {
	if fallbackConfigs == nil {
		return nil, fmt.Errorf("you must provide FallBackConfigs")
	}

	trojanFallBacks := make([]*coreConf.TrojanInboundFallback, len(fallbackConfigs))
	for i, c := range fallbackConfigs {

		if c.Dest == "" {
			return nil, fmt.Errorf("dest is required for fallback fialed")
		}

		var dest json.RawMessage
		dest, err := json.Marshal(c.Dest)
		if err != nil {
			return nil, fmt.Errorf("marshal dest %s config fialed: %s", dest, err)
		}
		trojanFallBacks[i] = &coreConf.TrojanInboundFallback{
			Name: c.SNI,
			Alpn: c.Alpn,
			Path: c.Path,
			Dest: dest,
			Xver: c.ProxyProtocolVer,
		}
	}
	return trojanFallBacks, nil
}
