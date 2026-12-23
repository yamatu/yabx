package xray

import (
	"context"
	"fmt"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/urconfig"
	"github.com/InazumaV/V2bX/conf"
	"github.com/InazumaV/V2bX/core/xray/app/dispatcher"
	log "github.com/sirupsen/logrus"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/features/outbound"
)

type DNSConfig struct {
	Servers []interface{} `json:"servers"`
	Tag     string        `json:"tag"`
}

func (c *Xray) AddNode(tag string, info *panel.NodeInfo, config *conf.Options) error {
	err := updateDNSConfig(info)
	if err != nil {
		return fmt.Errorf("build dns error: %s", err)
	}
	inboundConfig, err := buildInbound(config, info, tag)
	if err != nil {
		return fmt.Errorf("build inbound error: %s", err)
	}
	err = c.addInbound(inboundConfig)
	if err != nil {
		return fmt.Errorf("add inbound error: %s", err)
	}
	outBoundConfig, err := buildOutbound(config, tag)
	if err != nil {
		return fmt.Errorf("build outbound error: %s", err)
	}
	err = c.addOutbound(outBoundConfig)
	if err != nil {
		return fmt.Errorf("add outbound error: %s", err)
	}
	dispatcher.SetBlockQUIC(tag, config.XrayOptions != nil && config.XrayOptions.BlockQUIC)
	if err := c.applyResidentialBinding(tag, config); err != nil {
		return fmt.Errorf("apply residential proxy error: %w", err)
	}
	return nil
}

func (c *Xray) applyResidentialBinding(tag string, config *conf.Options) error {
	dir := urconfig.DefaultDir()
	bf, err := urconfig.LoadBindings(dir)
	if err != nil {
		log.WithField("tag", tag).Warnf("load residential bindings failed (continuing direct): %v", err)
		dispatcher.SetResidentialPolicy(tag, nil)
		return nil
	}
	nb := bf.LookupNodeBinding(tag)
	if nb == nil {
		dispatcher.SetResidentialPolicy(tag, nil)
		return nil
	}
	rt, err := urconfig.LoadRuntime(dir)
	if err != nil {
		return fmt.Errorf("load residential runtime config: %w", err)
	}
	mode, err := urconfig.NormalizeMode(nb.Mode)
	if err != nil {
		return err
	}
	outTag := ResidentialOutboundTag(tag)
	resOB, err := BuildResidentialOutbound(rt.SocksAddr, nb.LineID, rt.SocksPass, outTag)
	if err != nil {
		return err
	}
	if err := c.addOutbound(resOB); err != nil {
		return fmt.Errorf("add residential outbound: %w", err)
	}

	var matcher *urconfig.DomainMatcher
	var domainCount int
	if mode == urconfig.ModeDomains {
		domains := bf.EffectiveDomains(nb)
		matcher = urconfig.NewDomainMatcher(domains)
		domainCount = len(domains)
		if config.XrayOptions != nil && config.XrayOptions.DisableSniffing {
			log.WithField("tag", tag).Warn("residential domain split mode enabled while DisableSniffing=true: IP-based requests cannot be sniffed for domain rules")
		}
	}

	dispatcher.SetResidentialPolicy(tag, &dispatcher.ResidentialPolicy{
		OutboundTag: outTag,
		Mode:        mode,
		Matcher:     matcher,
		FailClosed:  nb.FailClosed,
		BlockQUIC:   nb.BlockQUIC,
		BlockUDP:    nb.BlockUDP,
	})
	log.WithFields(log.Fields{
		"tag":         tag,
		"line":        nb.LineID,
		"mode":        mode,
		"domains":     domainCount,
		"socks":       rt.SocksAddr,
		"fail_closed": nb.FailClosed,
		"block_quic":  nb.BlockQUIC,
		"block_udp":   nb.BlockUDP,
	}).Info("Residential exit proxy attached to Xray node")
	return nil
}

func (c *Xray) addInbound(config *core.InboundHandlerConfig) error {
	rawHandler, err := core.CreateObject(c.Server, config)
	if err != nil {
		return err
	}
	handler, ok := rawHandler.(inbound.Handler)
	if !ok {
		return fmt.Errorf("not an InboundHandler: %s", err)
	}
	if err := c.ihm.AddHandler(context.Background(), handler); err != nil {
		return err
	}
	return nil
}

func (c *Xray) addOutbound(config *core.OutboundHandlerConfig) error {
	rawHandler, err := core.CreateObject(c.Server, config)
	if err != nil {
		return err
	}
	handler, ok := rawHandler.(outbound.Handler)
	if !ok {
		return fmt.Errorf("not an InboundHandler: %s", err)
	}
	if err := c.ohm.AddHandler(context.Background(), handler); err != nil {
		return err
	}
	return nil
}

func (c *Xray) DelNode(tag string) error {
	dispatcher.SetBlockQUIC(tag, false)
	dispatcher.SetResidentialPolicy(tag, nil)
	_ = c.removeOutbound(ResidentialOutboundTag(tag))
	err := c.removeInbound(tag)
	if err != nil {
		return fmt.Errorf("remove in error: %s", err)
	}
	err = c.removeOutbound(tag)
	if err != nil {
		return fmt.Errorf("remove out error: %s", err)
	}
	return nil
}

func (c *Xray) removeInbound(tag string) error {
	return c.ihm.RemoveHandler(context.Background(), tag)
}

func (c *Xray) removeOutbound(tag string) error {
	err := c.ohm.RemoveHandler(context.Background(), tag)
	return err
}
