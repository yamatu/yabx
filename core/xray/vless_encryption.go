package xray

import (
	"encoding/base64"
	"strings"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/xtls/xray-core/proxy/vless"
)

const (
	vlessEncryptionPrefix             = "mlkem768x25519plus."
	vlessEncryptionInboundMode        = "mlkem768x25519plus.native.600s."
	vlessEncryptionOutboundMode       = "mlkem768x25519plus.native.0rtt."
	vlessEncryptionX25519KeySize      = 32
	vlessEncryptionMlkemSeedSize      = 64
	vlessEncryptionMlkemCipherKeySize = 1184
)

func resolveVlessInboundDecryption(v *panel.VAllssNode) string {
	if v == nil || !v.HasVlessInboundDecryption() {
		return "none"
	}

	decryption := v.NormalizedDecryption()
	if decryption == "" {
		return "none"
	}

	if isStructuredVlessEncryptionValue(decryption) {
		return decryption
	}

	if isRawBase64URLKey(decryption, vlessEncryptionX25519KeySize, vlessEncryptionMlkemSeedSize) {
		return vlessEncryptionInboundMode + decryption
	}

	return decryption
}

func resolveVlessOutboundEncryption(v *panel.VAllssNode) string {
	if v == nil || !v.HasVlessOutboundEncryption() {
		return ""
	}

	encryption := v.NormalizedEncryption()
	if encryption == "" {
		return ""
	}

	if isStructuredVlessEncryptionValue(encryption) {
		return encryption
	}

	if isRawBase64URLKey(encryption, vlessEncryptionX25519KeySize, vlessEncryptionMlkemCipherKeySize) {
		return vlessEncryptionOutboundMode + encryption
	}

	return encryption
}

func isStructuredVlessEncryptionValue(value string) bool {
	return strings.HasPrefix(value, vlessEncryptionPrefix)
}

// resolveVlessFlow returns the flow of the node's users and whether a
// configured flow was dropped. Vision needs raw TCP directly under TLS/REALITY,
// or VLESS encryption; anywhere else no client can use it, and keeping it makes
// xray reject every TCP request with "the client flow is empty".
func resolveVlessFlow(info *panel.NodeInfo) (flow string, dropped bool) {
	if info == nil || info.VAllss == nil {
		return "", false
	}
	v := info.VAllss
	flow = strings.TrimSpace(v.Flow)
	if flow == "" {
		return "", false
	}
	// "xtls-rprx-vision-udp443" only changes the client: the server side is plain Vision.
	if strings.HasPrefix(flow, vless.XRV) {
		flow = vless.XRV
	}
	if resolveVlessInboundDecryption(v) != "none" {
		return flow, false
	}
	switch v.Network {
	case "", "tcp", "raw":
		if info.Security == panel.Tls || info.Security == panel.Reality {
			return flow, false
		}
	}
	return "", true
}

func isRawBase64URLKey(value string, expectedLens ...int) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return false
	}
	for _, expectedLen := range expectedLens {
		if len(decoded) == expectedLen {
			return true
		}
	}
	return false
}
