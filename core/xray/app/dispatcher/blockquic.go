package dispatcher

import (
	"sync"

	"github.com/xtls/xray-core/common/net"
)

// blockQUICTags holds the inbound tags whose UDP/443 traffic is rejected.
// QUIC tunnelled through a TCP based transport such as xhttp suffers from
// head-of-line blocking and stalls; rejecting it makes browsers and Electron
// apps fall back to TCP, like xray's own client does with xudpProxyUDP443.
var blockQUICTags sync.Map

func SetBlockQUIC(tag string, block bool) {
	if block {
		blockQUICTags.Store(tag, struct{}{})
	} else {
		blockQUICTags.Delete(tag)
	}
}

func blocksQUIC(tag string, dest net.Destination) bool {
	if dest.Network != net.Network_UDP || dest.Port != 443 {
		return false
	}
	_, ok := blockQUICTags.Load(tag)
	return ok
}
