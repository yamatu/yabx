package dispatcher

import (
	"testing"

	"github.com/InazumaV/V2bX/common/urconfig"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
)

func TestResidentialPolicyMatching(t *testing.T) {
	allPolicy := &ResidentialPolicy{
		OutboundTag: "ur-res::node-a",
		Mode:        urconfig.ModeAll,
		FailClosed:  true,
		BlockQUIC:   true,
		BlockUDP:    true,
	}
	SetResidentialPolicy("node-a", allPolicy)
	t.Cleanup(func() { SetResidentialPolicy("node-a", nil) })

	if !blocksResidentialQUIC("node-a", net.UDPDestination(net.DomainAddress("google.com"), 443)) {
		t.Fatal("expected UDP/443 to be blocked for node-a")
	}
	if blocksResidentialQUIC("node-a", net.TCPDestination(net.DomainAddress("google.com"), 443)) {
		t.Fatal("TCP/443 must not be blocked as QUIC")
	}
	if !shouldRouteResidential(allPolicy, net.TCPDestination(net.ParseAddress("1.1.1.1"), 443), nil) {
		t.Fatal("ModeAll must match every target")
	}

	domPolicy := &ResidentialPolicy{
		OutboundTag: "ur-res::node-b",
		Mode:        urconfig.ModeDomains,
		Matcher:     urconfig.NewDomainMatcher([]string{"openai.com", "full:claude.ai"}),
		FailClosed:  true,
		BlockQUIC:   true,
	}
	if !shouldRouteResidential(domPolicy, net.TCPDestination(net.DomainAddress("api.openai.com"), 443), nil) {
		t.Fatal("expected api.openai.com to match domains policy")
	}
	if shouldRouteResidential(domPolicy, net.TCPDestination(net.DomainAddress("github.com"), 443), nil) {
		t.Fatal("github.com should stay direct in domains policy")
	}
	ob := &session.Outbound{
		RouteTarget: net.TCPDestination(net.DomainAddress("claude.ai"), 443),
	}
	if !shouldRouteResidential(domPolicy, net.TCPDestination(net.ParseAddress("104.18.0.1"), 443), ob) {
		t.Fatal("expected sniffed RouteTarget claude.ai to match domains policy")
	}
	if !isBlockedOutboundTag("block") || !isBlockedOutboundTag("BLACKHOLE") || isBlockedOutboundTag("IPv4_out") {
		t.Fatal("unexpected isBlockedOutboundTag result")
	}
}
