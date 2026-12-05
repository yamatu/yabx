package dispatcher

import (
	"testing"

	"github.com/xtls/xray-core/common/net"
)

func TestBlocksQUIC(t *testing.T) {
	SetBlockQUIC("on", true)
	t.Cleanup(func() { SetBlockQUIC("on", false) })
	ip := net.ParseAddress("142.250.0.1")
	tests := []struct {
		tag  string
		dest net.Destination
		want bool
	}{
		{"on", net.UDPDestination(ip, 443), true},
		{"on", net.UDPDestination(net.ParseAddress("www.google.com"), 443), true},
		{"on", net.TCPDestination(ip, 443), false},
		{"on", net.UDPDestination(ip, 53), false},
		{"off", net.UDPDestination(ip, 443), false},
	}
	for _, tt := range tests {
		if got := blocksQUIC(tt.tag, tt.dest); got != tt.want {
			t.Errorf("blocksQUIC(%q, %v) = %v, want %v", tt.tag, tt.dest, got, tt.want)
		}
	}
	SetBlockQUIC("on", false)
	if blocksQUIC("on", net.UDPDestination(ip, 443)) {
		t.Error("blocksQUIC still true after SetBlockQUIC(false)")
	}
}
