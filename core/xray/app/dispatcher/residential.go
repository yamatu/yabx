package dispatcher

import (
	"strings"
	"sync"

	"github.com/InazumaV/V2bX/common/urconfig"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
)

// ResidentialPolicy defines per-inbound residential proxy routing applied by
// DefaultDispatcher after security/block rules.
type ResidentialPolicy struct {
	OutboundTag string
	Mode        string // urconfig.ModeAll or urconfig.ModeDomains
	Matcher     *urconfig.DomainMatcher
	FailClosed  bool
	BlockQUIC   bool
	BlockUDP    bool
}

var residentialPolicies sync.Map

// SetResidentialPolicy registers or clears the residential routing policy for an inbound tag.
func SetResidentialPolicy(tag string, p *ResidentialPolicy) {
	if p == nil {
		residentialPolicies.Delete(tag)
		return
	}
	residentialPolicies.Store(tag, p)
}

// GetResidentialPolicy returns the residential policy registered for tag, if any.
func GetResidentialPolicy(tag string) *ResidentialPolicy {
	v, ok := residentialPolicies.Load(tag)
	if !ok {
		return nil
	}
	p, _ := v.(*ResidentialPolicy)
	return p
}

func blocksResidentialQUIC(tag string, dest net.Destination) bool {
	if dest.Network != net.Network_UDP || dest.Port != 443 {
		return false
	}
	p := GetResidentialPolicy(tag)
	return p != nil && p.BlockQUIC
}

func isBlockedOutboundTag(tag string) bool {
	switch strings.ToLower(strings.TrimSpace(tag)) {
	case "block", "blackhole", "reject":
		return true
	default:
		return false
	}
}

func shouldRouteResidential(p *ResidentialPolicy, dest net.Destination, ob *session.Outbound) bool {
	if p == nil {
		return false
	}
	if p.Mode == urconfig.ModeAll {
		return true
	}
	if p.Mode != urconfig.ModeDomains || p.Matcher == nil || p.Matcher.Empty() {
		return false
	}
	if dest.Address != nil && dest.Address.Family().IsDomain() && p.Matcher.Match(dest.Address.Domain()) {
		return true
	}
	if ob != nil {
		if ob.RouteTarget.IsValid() && ob.RouteTarget.Address.Family().IsDomain() && p.Matcher.Match(ob.RouteTarget.Address.Domain()) {
			return true
		}
		if ob.OriginalTarget.IsValid() && ob.OriginalTarget.Address.Family().IsDomain() && p.Matcher.Match(ob.OriginalTarget.Address.Domain()) {
			return true
		}
	}
	return false
}
