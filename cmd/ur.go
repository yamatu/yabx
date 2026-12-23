package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/InazumaV/V2bX/common/urconfig"
	"github.com/InazumaV/V2bX/conf"
	"github.com/spf13/cobra"
)

const defaultTestTargetURL = "https://www.gstatic.com/generate_204"

type urTestTarget struct {
	LineID     string
	Name       string
	ExpectedIP string
	SocksAddr  string
	SocksPass  string
	TargetURL  string
	IPCheckURL string
	CheckIP    bool
	Timeout    time.Duration
}

type urTestOutcome struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	OK         bool   `json:"ok"`
	HTTPCode   int    `json:"http_code"`
	MS         int64  `json:"ms"`
	Expected   string `json:"expected_ip,omitempty"`
	EgressIP   string `json:"egress_ip,omitempty"`
	FraudScore *int   `json:"fraud_score,omitempty"`
	Err        string `json:"err,omitempty"`
}

var urGlobalOpts struct {
	configPath string
	urDir      string
}

var urCommand = &cobra.Command{
	Use:   "ur",
	Short: "Manage URnetwork residential exit proxies for V2bX Xray nodes",
}

func init() {
	urCommand.PersistentFlags().StringVarP(&urGlobalOpts.configPath, "config", "c", "/etc/V2bX/config.json", "V2bX config file path")
	urCommand.PersistentFlags().StringVar(&urGlobalOpts.urDir, "ur-dir", "", "URnetwork data directory (default /etc/V2bX/ur or $V2BX_UR_DIR)")

	urCommand.AddCommand(
		newURStatusCmd(),
		newURNodesCmd(),
		newURLinesCmd(),
		newURBindCmd(),
		newURUnbindCmd(),
		newURDomainsCmd(),
		newURTestCmd(),
	)
	command.AddCommand(urCommand)
}

func resolveURDirFlag() string {
	if s := strings.TrimSpace(urGlobalOpts.urDir); s != "" {
		return s
	}
	return urconfig.DefaultDir()
}

type urGatewayHealth struct {
	OK        bool   `json:"ok"`
	Lines     int    `json:"lines"`
	Res       int    `json:"res"`
	ISP       int    `json:"isp"`
	DC        int    `json:"dc"`
	SocksAddr string `json:"socks_addr"`
}

func fetchGatewayHealth(apiAddr string) (*urGatewayHealth, bool) {
	if strings.TrimSpace(apiAddr) == "" {
		return nil, false
	}
	hc := &http.Client{Timeout: 2 * time.Second}
	resp, err := hc.Get("http://" + apiAddr + "/healthz")
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	var h urGatewayHealth
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return nil, false
	}
	return &h, h.OK
}

func notifyGatewayReload(apiAddr string) bool {
	if strings.TrimSpace(apiAddr) == "" {
		return false
	}
	hc := &http.Client{Timeout: 3 * time.Second}
	resp, err := hc.Post("http://"+apiAddr+"/reload", "application/json", nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

type xrayNodeEntry struct {
	Index    int
	Tag      string
	Protocol string
	NodeID   int
	CoreType string
	IsXray   bool
}

func loadConfiguredNodes(configPath string) ([]xrayNodeEntry, error) {
	c := conf.New()
	if err := c.LoadFromPath(configPath); err != nil {
		return nil, err
	}
	out := make([]xrayNodeEntry, 0, len(c.NodeConfig))
	for i, nc := range c.NodeConfig {
		coreType := urconfig.NodeCoreType(nc, c.CoresConfig)
		out = append(out, xrayNodeEntry{
			Index:    i + 1,
			Tag:      urconfig.NodeTag(nc),
			Protocol: urconfig.NormalizeNodeType(nc.ApiConfig.NodeType),
			NodeID:   nc.ApiConfig.NodeID,
			CoreType: coreType,
			IsXray:   coreType == "xray",
		})
	}
	return out, nil
}

// --- ur status ---

func newURStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show URnetwork gateway, residential pool, and Xray node binding summary",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runURStatus(cmd.OutOrStdout(), urGlobalOpts.configPath, resolveURDirFlag())
		},
	}
}

func runURStatus(w io.Writer, configPath, dir string) error {
	rt, err := urconfig.LoadRuntime(dir)
	if err != nil {
		return err
	}
	lf, err := urconfig.LoadLines(dir)
	if err != nil {
		return err
	}
	bf, err := urconfig.LoadBindings(dir)
	if err != nil {
		return err
	}

	health, running := fetchGatewayHealth(rt.APIAddr)
	if running {
		fmt.Fprintf(w, "家宽网关: 运行中 (SOCKS5 %s | 已加载 %d 条)\n", health.SocksAddr, health.Lines)
	} else {
		fmt.Fprintf(w, "家宽网关: 未运行 (配置 SOCKS5 %s)\n", rt.SocksAddr)
	}

	resN, ispN, dcN, verN := 0, 0, 0, 0
	for _, l := range lf.Lines {
		switch l.Kind {
		case urconfig.KindResidential:
			resN++
		case urconfig.KindISP:
			ispN++
		default:
			dcN++
		}
		if l.Verified {
			verN++
		}
	}
	fmt.Fprintf(w, "节点池: 共 %d 条 (真家宽 %d / 运营商 %d / 机房 %d | Xray实测通过 %d)\n",
		len(lf.Lines), resN, ispN, dcN, verN)
	if kver, ok := urKernelAvailable(); ok {
		fmt.Fprintf(w, "测试内核: %s (V2bX 内置)\n", kver)
	}

	nodes, nerr := loadConfiguredNodes(configPath)
	if nerr != nil {
		fmt.Fprintf(w, "V2bX 节点配置 (%s): 读取失败 (%v)\n", configPath, nerr)
		return nil
	}

	fmt.Fprintln(w, "Xray 节点家宽绑定:")
	xrayCount := 0
	nonXrayCount := 0
	for _, n := range nodes {
		if !n.IsXray {
			nonXrayCount++
			continue
		}
		xrayCount++
		nb := bf.LookupNodeBinding(n.Tag)
		if nb == nil {
			fmt.Fprintf(w, "  %d. [%s:%d] %s  ->  直连\n", xrayCount, n.Protocol, n.NodeID, n.Tag)
			continue
		}
		modeDesc := "全局"
		if nb.Mode == urconfig.ModeDomains {
			modeDesc = fmt.Sprintf("域名分流(%d条)", len(bf.EffectiveDomains(nb)))
		}
		fmt.Fprintf(w, "  %d. [%s:%d] %s  ->  %s (%s | %s)\n",
			xrayCount, n.Protocol, n.NodeID, n.Tag, lf.DescribeLine(nb.LineID), nb.LineID, modeDesc)
	}
	if xrayCount == 0 {
		fmt.Fprintln(w, "  (未发现 Xray 节点)")
	}
	if nonXrayCount > 0 {
		fmt.Fprintf(w, "  (另有 %d 个非 Xray 节点，仅 Xray 节点支持家宽代理)\n", nonXrayCount)
	}
	return nil
}

// --- ur nodes ---

func newURNodesCmd() *cobra.Command {
	var plain bool
	cmd := &cobra.Command{
		Use:   "nodes",
		Short: "List configured Xray nodes and their residential binding status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runURNodes(cmd.OutOrStdout(), urGlobalOpts.configPath, resolveURDirFlag(), plain)
		},
	}
	cmd.Flags().BoolVar(&plain, "plain", false, "output TSV rows for menu scripts")
	return cmd
}

func runURNodes(w io.Writer, configPath, dir string, plain bool) error {
	nodes, err := loadConfiguredNodes(configPath)
	if err != nil {
		return err
	}
	lf, err := urconfig.LoadLines(dir)
	if err != nil {
		return err
	}
	bf, err := urconfig.LoadBindings(dir)
	if err != nil {
		return err
	}

	xrayNodes := make([]xrayNodeEntry, 0, len(nodes))
	for _, n := range nodes {
		if n.IsXray {
			xrayNodes = append(xrayNodes, n)
		}
	}

	if plain {
		for i, n := range xrayNodes {
			nb := bf.LookupNodeBinding(n.Tag)
			enabled := "0"
			lineID := "-"
			mode := "direct"
			desc := "直连"
			domCount := 0
			if nb != nil {
				enabled = "1"
				lineID = nb.LineID
				mode = nb.Mode
				desc = lf.DescribeLine(nb.LineID)
				if nb.Mode == urconfig.ModeDomains {
					domCount = len(bf.EffectiveDomains(nb))
				}
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%d\t%s\t%s\t%s\t%d\t%s\n",
				i+1, n.Tag, n.Protocol, n.NodeID, enabled, lineID, mode, domCount, desc)
		}
		return nil
	}

	if len(xrayNodes) == 0 {
		fmt.Fprintln(w, "未找到已配置的 Xray 节点。")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\t节点标识\t协议\tNodeID\t状态\t出口ID\t模式\t说明")
	for i, n := range xrayNodes {
		nb := bf.LookupNodeBinding(n.Tag)
		if nb == nil {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t直连\t-\t-\t未启用家宽\n", i+1, n.Tag, n.Protocol, n.NodeID)
			continue
		}
		modeDesc := "全局"
		if nb.Mode == urconfig.ModeDomains {
			modeDesc = fmt.Sprintf("分流(%d域名)", len(bf.EffectiveDomains(nb)))
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t家宽\t%s\t%s\t%s\n",
			i+1, n.Tag, n.Protocol, n.NodeID, nb.LineID, modeDesc, lf.DescribeLine(nb.LineID))
	}
	return tw.Flush()
}

// --- ur lines ---

func newURLinesCmd() *cobra.Command {
	var kind, country string
	var verifiedOnly, withPools, plain bool
	cmd := &cobra.Command{
		Use:   "lines",
		Short: "List probed URnetwork residential/ISP/datacenter exits",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runURLines(cmd.OutOrStdout(), resolveURDirFlag(), kind, country, verifiedOnly, withPools, plain)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "all", "filter by kind: res | isp | dc | all")
	cmd.Flags().StringVar(&country, "country", "", "filter by ISO-2 country code (e.g. US)")
	cmd.Flags().BoolVar(&verifiedOnly, "verified-only", false, "only show exits verified by Xray kernel")
	cmd.Flags().BoolVar(&withPools, "with-pools", false, "include auto-res / auto-res-<CC> failover pools at top")
	cmd.Flags().BoolVar(&plain, "plain", false, "output TSV rows for menu scripts")
	return cmd
}

type displayExit struct {
	ID         string
	KindLabel  string
	Kind       string
	Country    string
	FraudText  string
	LatencyStr string
	VerifyStr  string
	IP         string
	Name       string
}

func buildDisplayExits(lf *urconfig.LinesFile, kind, country string, verifiedOnly, withPools bool) []displayExit {
	kind = strings.ToLower(strings.TrimSpace(kind))
	country = strings.ToUpper(strings.TrimSpace(country))

	var out []displayExit
	if withPools {
		ccs := lf.ResidentialCountries()
		if len(ccs) > 0 && (kind == "" || kind == "all" || kind == urconfig.KindResidential) {
			if country == "" {
				out = append(out, displayExit{
					ID:         urconfig.AutoResID,
					KindLabel:  "优选池",
					Kind:       "pool",
					Country:    "ALL",
					FraudText:  "自动",
					LatencyStr: "-",
					VerifyStr:  "fail-closed",
					IP:         "-",
					Name:       "🏠 全部真家宽自动优选/故障转移池",
				})
			}
			for _, cc := range ccs {
				if country != "" && cc != country {
					continue
				}
				id := urconfig.AutoResCCPrefix + strings.ToLower(cc)
				out = append(out, displayExit{
					ID:         id,
					KindLabel:  "优选池",
					Kind:       "pool",
					Country:    cc,
					FraudText:  "自动",
					LatencyStr: "-",
					VerifyStr:  "fail-closed",
					IP:         "-",
					Name:       fmt.Sprintf("🏠 %s 真家宽自动故障转移池", cc),
				})
			}
		}
	}

	lines := make([]urconfig.Line, 0, len(lf.Lines))
	for _, l := range lf.Lines {
		if kind != "" && kind != "all" && l.Kind != kind {
			continue
		}
		if country != "" && !strings.EqualFold(l.Country, country) {
			continue
		}
		if verifiedOnly && !l.Verified {
			continue
		}
		lines = append(lines, l)
	}

	orderK := func(k string) int {
		switch k {
		case urconfig.KindResidential:
			return 0
		case urconfig.KindISP:
			return 1
		default:
			return 2
		}
	}
	fraudVal := func(f *int) int {
		if f == nil {
			return 99
		}
		return *f
	}
	sort.Slice(lines, func(i, j int) bool {
		if orderK(lines[i].Kind) != orderK(lines[j].Kind) {
			return orderK(lines[i].Kind) < orderK(lines[j].Kind)
		}
		if lines[i].Verified != lines[j].Verified {
			return lines[i].Verified
		}
		if fraudVal(lines[i].Fraud) != fraudVal(lines[j].Fraud) {
			return fraudVal(lines[i].Fraud) < fraudVal(lines[j].Fraud)
		}
		return lines[i].MS < lines[j].MS
	})

	for _, l := range lines {
		kl := "机房"
		if l.Kind == urconfig.KindResidential {
			kl = "真家宽"
		} else if l.Kind == urconfig.KindISP {
			kl = "运营商"
		}
		ft := "-"
		if l.Fraud != nil {
			ft = fmt.Sprintf("%d分", *l.Fraud)
		}
		lat := "-"
		if l.Verified && l.VerifiedMS > 0 {
			lat = fmt.Sprintf("%dms", l.VerifiedMS)
		} else if l.MS > 0 {
			lat = fmt.Sprintf("%dms", l.MS)
		}
		ver := "未测"
		if l.Verified {
			ver = "PASS"
		}
		out = append(out, displayExit{
			ID:         l.ID,
			KindLabel:  kl,
			Kind:       l.Kind,
			Country:    l.Country,
			FraudText:  ft,
			LatencyStr: lat,
			VerifyStr:  ver,
			IP:         l.IP,
			Name:       l.Name,
		})
	}
	return out
}

func runURLines(w io.Writer, dir, kind, country string, verifiedOnly, withPools, plain bool) error {
	lf, err := urconfig.LoadLines(dir)
	if err != nil {
		return err
	}
	exits := buildDisplayExits(lf, kind, country, verifiedOnly, withPools)
	if plain {
		for i, e := range exits {
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
				i+1, e.ID, e.KindLabel, e.Country, e.FraudText, e.LatencyStr, e.VerifyStr, e.IP, e.Name)
		}
		return nil
	}
	if len(exits) == 0 {
		fmt.Fprintln(w, "暂无匹配的出口节点，请先执行探测。")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tID\t类型\t国家\t欺诈分\t延迟\t内核验收\t出口IP\t名称")
	for i, e := range exits {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			i+1, e.ID, e.KindLabel, e.Country, e.FraudText, e.LatencyStr, e.VerifyStr, e.IP, e.Name)
	}
	return tw.Flush()
}

// --- ur bind ---

func newURBindCmd() *cobra.Command {
	var nodeTarget, lineID, mode, preset, domainsCSV string
	var failClosed, blockQUIC, blockUDP, blockUDPSet bool

	cmd := &cobra.Command{
		Use:   "bind",
		Short: "Bind one or all Xray nodes to a URnetwork residential exit",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			blockUDPSet = cmd.Flags().Changed("block-udp")
			return runURBind(cmd.OutOrStdout(), urBindParams{
				ConfigPath:  urGlobalOpts.configPath,
				URDir:       resolveURDirFlag(),
				NodeTarget:  nodeTarget,
				LineID:      lineID,
				Mode:        mode,
				Preset:      preset,
				DomainsCSV:  domainsCSV,
				FailClosed:  failClosed,
				BlockQUIC:   blockQUIC,
				BlockUDP:    blockUDP,
				BlockUDPSet: blockUDPSet,
			})
		},
	}
	cmd.Flags().StringVar(&nodeTarget, "node", "", "Xray node tag (or 'all' for all Xray nodes)")
	cmd.Flags().StringVar(&lineID, "line", "", "exit line ID (e.g. us-1, auto-res, auto-res-us)")
	cmd.Flags().StringVar(&mode, "mode", urconfig.ModeAll, "routing mode: all (全局走家宽) or domains (按域名分流)")
	cmd.Flags().StringVar(&preset, "preset", "", "domain preset for domains mode: ai | streaming | social-finance | ai+streaming | all-preset")
	cmd.Flags().StringVar(&domainsCSV, "domains", "", "comma-separated custom domains for domains mode (e.g. openai.com,full:claude.ai)")
	cmd.Flags().BoolVar(&failClosed, "fail-closed", true, "drop traffic instead of leaking VPS IP when exit is unavailable")
	cmd.Flags().BoolVar(&blockQUIC, "block-quic", true, "reject UDP/443 (QUIC) so clients fall back to TCP")
	cmd.Flags().BoolVar(&blockUDP, "block-udp", false, "reject non-QUIC UDP on residential traffic (defaults to true in all mode, false in domains mode)")
	_ = cmd.MarkFlagRequired("node")
	_ = cmd.MarkFlagRequired("line")
	return cmd
}

type urBindParams struct {
	ConfigPath  string
	URDir       string
	NodeTarget  string
	LineID      string
	Mode        string
	Preset      string
	DomainsCSV  string
	FailClosed  bool
	BlockQUIC   bool
	BlockUDP    bool
	BlockUDPSet bool
}

func runURBind(w io.Writer, p urBindParams) error {
	normMode, err := urconfig.NormalizeMode(p.Mode)
	if err != nil {
		return err
	}

	lf, err := urconfig.LoadLines(p.URDir)
	if err != nil {
		return err
	}
	lineID := strings.ToLower(strings.TrimSpace(p.LineID))
	if !lf.IsValidLineTarget(lineID) {
		return fmt.Errorf("unknown exit %q (not found in %s and not auto-res/auto-res-XX)", p.LineID, urconfig.Paths(p.URDir).Lines)
	}

	nodes, err := loadConfiguredNodes(p.ConfigPath)
	if err != nil {
		return err
	}

	var targets []string
	if strings.EqualFold(strings.TrimSpace(p.NodeTarget), "all") {
		for _, n := range nodes {
			if n.IsXray {
				targets = append(targets, n.Tag)
			}
		}
		if len(targets) == 0 {
			return errors.New("no Xray nodes found in config")
		}
	} else {
		found := false
		for _, n := range nodes {
			if n.Tag == p.NodeTarget {
				if !n.IsXray {
					return fmt.Errorf("node %q uses core %q; residential proxy integration currently supports Xray nodes only", n.Tag, n.CoreType)
				}
				found = true
				targets = append(targets, n.Tag)
				break
			}
		}
		if !found {
			return fmt.Errorf("Xray node %q not found in %s", p.NodeTarget, p.ConfigPath)
		}
	}

	if _, err := urconfig.EnsureRuntime(p.URDir); err != nil {
		return err
	}
	bf, err := urconfig.LoadBindings(p.URDir)
	if err != nil {
		return err
	}

	var customDomains []string
	if normMode == urconfig.ModeDomains {
		if strings.TrimSpace(p.Preset) != "" {
			doms, ok := urconfig.PresetDomains(p.Preset)
			if !ok {
				return fmt.Errorf("unknown domain preset %q", p.Preset)
			}
			customDomains = append(customDomains, doms...)
		}
		if strings.TrimSpace(p.DomainsCSV) != "" {
			customDomains = append(customDomains, urconfig.CleanDomains([]string{p.DomainsCSV})...)
		}
		customDomains = urconfig.CleanDomains(customDomains)
	}

	blockUDP := p.BlockUDP
	if !p.BlockUDPSet {
		blockUDP = normMode == urconfig.ModeAll
	}

	for _, tag := range targets {
		nb := &urconfig.NodeBinding{
			Enable:     true,
			LineID:     lineID,
			Mode:       normMode,
			Domains:    customDomains,
			FailClosed: p.FailClosed,
			BlockQUIC:  p.BlockQUIC,
			BlockUDP:   blockUDP,
		}
		bf.Nodes[tag] = nb
	}

	if err := urconfig.SaveBindings(p.URDir, bf); err != nil {
		return err
	}

	for _, tag := range targets {
		nb := bf.Nodes[tag]
		if normMode == urconfig.ModeDomains {
			fmt.Fprintf(w, "OK 已绑定节点 %s -> %s (%s) | 模式: 域名分流 (%d 条规则)\n",
				tag, lineID, lf.DescribeLine(lineID), len(bf.EffectiveDomains(nb)))
		} else {
			fmt.Fprintf(w, "OK 已绑定节点 %s -> %s (%s) | 模式: 全局走家宽 (fail_closed=%v, block_quic=%v, block_udp=%v)\n",
				tag, lineID, lf.DescribeLine(lineID), nb.FailClosed, nb.BlockQUIC, nb.BlockUDP)
		}
	}
	return nil
}

// --- ur unbind ---

func newURUnbindCmd() *cobra.Command {
	var nodeTarget string
	cmd := &cobra.Command{
		Use:   "unbind",
		Short: "Disable residential proxy on one or all Xray nodes (revert to direct)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runURUnbind(cmd.OutOrStdout(), resolveURDirFlag(), nodeTarget)
		},
	}
	cmd.Flags().StringVar(&nodeTarget, "node", "", "Xray node tag (or 'all')")
	_ = cmd.MarkFlagRequired("node")
	return cmd
}

func runURUnbind(w io.Writer, dir, nodeTarget string) error {
	bf, err := urconfig.LoadBindings(dir)
	if err != nil {
		return err
	}
	if strings.EqualFold(strings.TrimSpace(nodeTarget), "all") {
		count := len(bf.Nodes)
		bf.Nodes = map[string]*urconfig.NodeBinding{}
		if err := urconfig.SaveBindings(dir, bf); err != nil {
			return err
		}
		fmt.Fprintf(w, "OK 已清除全部 %d 个节点的家宽绑定（恢复直连）\n", count)
		return nil
	}
	if _, ok := bf.Nodes[nodeTarget]; !ok {
		fmt.Fprintf(w, "节点 %s 当前未绑定家宽，无需操作\n", nodeTarget)
		return nil
	}
	delete(bf.Nodes, nodeTarget)
	if err := urconfig.SaveBindings(dir, bf); err != nil {
		return err
	}
	fmt.Fprintf(w, "OK 已关闭节点 %s 的家宽代理（恢复直连）\n", nodeTarget)
	return nil
}

// --- ur domains ---

func newURDomainsCmd() *cobra.Command {
	var nodeTag, domainsCSV, preset string
	cmd := &cobra.Command{
		Use:   "domains [show|presets|set|add|remove|preset|reset]",
		Short: "View or customize domain split-routing rules (global default or per-node)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			action := "show"
			if len(args) == 1 {
				action = strings.ToLower(strings.TrimSpace(args[0]))
			}
			return runURDomains(cmd.OutOrStdout(), resolveURDirFlag(), action, nodeTag, domainsCSV, preset)
		},
	}
	cmd.Flags().StringVar(&nodeTag, "node", "", "target Xray node tag (omit to edit global default split domains)")
	cmd.Flags().StringVar(&domainsCSV, "domains", "", "comma-separated domains (supports example.com, full:a.b, keyword:foo)")
	cmd.Flags().StringVar(&preset, "preset", "", "preset key: ai | streaming | social-finance | ai+streaming | all-preset")
	return cmd
}

func runURDomains(w io.Writer, dir, action, nodeTag, domainsCSV, preset string) error {
	if action == "presets" {
		for i, p := range urconfig.DomainPresets() {
			fmt.Fprintf(w, "%d. %-16s %s (%d条) - %s\n", i+1, p.Key, p.Title, len(p.Domains), p.Description)
		}
		return nil
	}

	bf, err := urconfig.LoadBindings(dir)
	if err != nil {
		return err
	}

	var nb *urconfig.NodeBinding
	scope := "全局默认分流域名"
	if strings.TrimSpace(nodeTag) != "" {
		nb = bf.Nodes[nodeTag]
		if nb == nil {
			return fmt.Errorf("节点 %q 尚未绑定家宽，请先执行绑定", nodeTag)
		}
		scope = fmt.Sprintf("节点 %s 专属分流域名", nodeTag)
	}

	getList := func() []string {
		if nb != nil {
			if len(nb.Domains) > 0 {
				return nb.Domains
			}
			return bf.DefaultDomains
		}
		return bf.DefaultDomains
	}
	setList := func(doms []string) {
		cleaned := urconfig.CleanDomains(doms)
		if nb != nil {
			nb.Domains = cleaned
		} else {
			bf.DefaultDomains = cleaned
		}
	}

	switch action {
	case "show":
		cur := getList()
		if nb != nil && len(nb.Domains) == 0 {
			fmt.Fprintf(w, "%s (当前继承全局默认，共 %d 条):\n", scope, len(cur))
		} else {
			fmt.Fprintf(w, "%s (共 %d 条):\n", scope, len(cur))
		}
		for i, d := range cur {
			fmt.Fprintf(w, "  %2d. %s\n", i+1, d)
		}
		fmt.Fprintln(w, "\n规则语法: example.com(后缀匹配) | full:api.example.com(精确) | keyword:openai(关键词)")
		return nil

	case "set":
		doms := urconfig.CleanDomains([]string{domainsCSV})
		if len(doms) == 0 {
			return errors.New("请通过 --domains 指定至少一个有效域名")
		}
		setList(doms)

	case "add":
		extra := urconfig.CleanDomains([]string{domainsCSV})
		if len(extra) == 0 {
			return errors.New("请通过 --domains 指定要添加的域名")
		}
		merged := append([]string{}, getList()...)
		merged = append(merged, extra...)
		setList(merged)

	case "remove", "del":
		rm := make(map[string]bool)
		for _, d := range urconfig.CleanDomains([]string{domainsCSV}) {
			rm[d] = true
		}
		if len(rm) == 0 {
			return errors.New("请通过 --domains 指定要删除的域名")
		}
		cur := getList()
		kept := make([]string, 0, len(cur))
		for _, d := range cur {
			if !rm[d] {
				kept = append(kept, d)
			}
		}
		if len(kept) == 0 && nb == nil {
			return errors.New("全局默认分流域名不能为空，如需清空请使用 reset")
		}
		setList(kept)

	case "preset":
		doms, ok := urconfig.PresetDomains(preset)
		if !ok {
			return fmt.Errorf("未知预设 %q，可选: ai / streaming / social-finance / ai+streaming / all-preset", preset)
		}
		setList(doms)

	case "reset":
		if nb != nil {
			nb.Domains = nil
		} else {
			bf.DefaultDomains = urconfig.DefaultDomains()
		}

	default:
		return fmt.Errorf("unknown domains action %q (want show|presets|set|add|remove|preset|reset)", action)
	}

	if err := urconfig.SaveBindings(dir, bf); err != nil {
		return err
	}
	fmt.Fprintf(w, "OK 已更新 %s (当前 %d 条规则)\n", scope, len(getList()))
	return nil
}

// --- ur test (uses V2bX's own built-in Xray kernel!) ---

func newURTestCmd() *cobra.Command {
	var lineFilter, nodeTag, kind, targetURL, ipCheckURL string
	var workers int
	var timeout time.Duration
	var prune, checkIP, jsonOut bool

	cmd := &cobra.Command{
		Use:   "test",
		Short: "Verify residential exits using V2bX's built-in Xray kernel (no external sing-box)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runURTest(cmd.Context(), cmd.OutOrStdout(), urTestParams{
				URDir:      resolveURDirFlag(),
				LineFilter: lineFilter,
				NodeTag:    nodeTag,
				Kind:       kind,
				TargetURL:  targetURL,
				IPCheckURL: ipCheckURL,
				Workers:    workers,
				Timeout:    timeout,
				Prune:      prune,
				CheckIP:    checkIP,
				JSONOut:    jsonOut,
			})
		},
	}
	cmd.Flags().StringVar(&lineFilter, "line", "", "test a single exit line ID or pool (e.g. us-1, auto-res)")
	cmd.Flags().StringVar(&nodeTag, "node", "", "test the residential exit currently bound to a specific V2bX Xray node")
	cmd.Flags().StringVar(&kind, "kind", "all", "when batch testing, filter by kind: res | isp | dc | all")
	cmd.Flags().StringVar(&targetURL, "target-url", defaultTestTargetURL, "connectivity test URL")
	cmd.Flags().StringVar(&ipCheckURL, "ip-check-url", "", "optional custom IP check JSON endpoint (default my.ippure.com -> ipify)")
	cmd.Flags().IntVar(&workers, "workers", 6, "concurrent Xray kernel test workers")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "per-request timeout")
	cmd.Flags().BoolVar(&prune, "prune", false, "remove failed lines from lines.json and reload v2bx-ur")
	cmd.Flags().BoolVar(&checkIP, "check-ip", true, "verify actual egress IP through Xray kernel")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print results as JSON")
	return cmd
}

type urTestParams struct {
	URDir      string
	LineFilter string
	NodeTag    string
	Kind       string
	TargetURL  string
	IPCheckURL string
	Workers    int
	Timeout    time.Duration
	Prune      bool
	CheckIP    bool
	JSONOut    bool
}

func runURTest(ctx context.Context, w io.Writer, p urTestParams) error {
	kver, ok := urKernelAvailable()
	if !ok {
		return errors.New("当前 V2bX 二进制未编译 xray 内核，无法执行内置内核测试")
	}

	rt, err := urconfig.LoadRuntime(p.URDir)
	if err != nil {
		return err
	}
	lf, err := urconfig.LoadLines(p.URDir)
	if err != nil {
		return err
	}

	var targets []urTestTarget
	testingNodeMode := false

	if strings.TrimSpace(p.NodeTag) != "" {
		bf, err := urconfig.LoadBindings(p.URDir)
		if err != nil {
			return err
		}
		nb := bf.LookupNodeBinding(p.NodeTag)
		if nb == nil {
			return fmt.Errorf("节点 %q 当前未绑定家宽代理（直连状态）", p.NodeTag)
		}
		testingNodeMode = true
		expIP := ""
		if l := lf.FindLine(nb.LineID); l != nil {
			expIP = l.IP
		}
		targets = append(targets, urTestTarget{
			LineID:     nb.LineID,
			Name:       fmt.Sprintf("节点 %s -> %s", p.NodeTag, lf.DescribeLine(nb.LineID)),
			ExpectedIP: expIP,
			SocksAddr:  rt.SocksAddr,
			SocksPass:  rt.SocksPass,
			TargetURL:  p.TargetURL,
			IPCheckURL: p.IPCheckURL,
			CheckIP:    p.CheckIP,
			Timeout:    p.Timeout,
		})
	} else if strings.TrimSpace(p.LineFilter) != "" {
		lid := strings.ToLower(strings.TrimSpace(p.LineFilter))
		expIP := ""
		name := lf.DescribeLine(lid)
		if l := lf.FindLine(lid); l != nil {
			expIP = l.IP
			name = l.Name
		}
		targets = append(targets, urTestTarget{
			LineID:     lid,
			Name:       name,
			ExpectedIP: expIP,
			SocksAddr:  rt.SocksAddr,
			SocksPass:  rt.SocksPass,
			TargetURL:  p.TargetURL,
			IPCheckURL: p.IPCheckURL,
			CheckIP:    p.CheckIP,
			Timeout:    p.Timeout,
		})
	} else {
		k := strings.ToLower(strings.TrimSpace(p.Kind))
		for _, l := range lf.Lines {
			if k != "" && k != "all" && l.Kind != k {
				continue
			}
			targets = append(targets, urTestTarget{
				LineID:     l.ID,
				Name:       l.Name,
				ExpectedIP: l.IP,
				SocksAddr:  rt.SocksAddr,
				SocksPass:  rt.SocksPass,
				TargetURL:  p.TargetURL,
				IPCheckURL: p.IPCheckURL,
				CheckIP:    p.CheckIP,
				Timeout:    p.Timeout,
			})
		}
	}

	if len(targets) == 0 {
		return errors.New("没有可测试的家宽出口，请先执行探测")
	}

	if !p.JSONOut {
		fmt.Fprintf(w, "使用 V2bX 内置内核 [%s] 通过 %s 测试 %d 条出口...\n", kver, rt.SocksAddr, len(targets))
	}

	workers := p.Workers
	if workers <= 0 {
		workers = 6
	}
	if workers > len(targets) {
		workers = len(targets)
	}

	outcomes := make([]urTestOutcome, len(targets))
	jobs := make(chan int, len(targets))
	for i := range targets {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for wIdx := 0; wIdx < workers; wIdx++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				outcomes[idx] = probeViaXrayKernel(ctx, targets[idx])
			}
		}()
	}
	wg.Wait()

	// Persist verification metadata back into lines.json for concrete line IDs.
	byID := make(map[string]urTestOutcome, len(outcomes))
	passed := 0
	for _, o := range outcomes {
		byID[strings.ToLower(o.ID)] = o
		if o.OK {
			passed++
		}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	changed := false
	keptLines := make([]urconfig.Line, 0, len(lf.Lines))
	for i := range lf.Lines {
		l := lf.Lines[i]
		o, tested := byID[strings.ToLower(l.ID)]
		if tested {
			changed = true
			l.Verified = o.OK
			l.VerifiedAt = nowStr
			if o.OK {
				l.VerifiedMS = o.MS
				if o.EgressIP != "" {
					l.VerifiedIP = o.EgressIP
				}
			} else if p.Prune {
				continue
			}
		}
		keptLines = append(keptLines, l)
	}
	if changed {
		lf.Lines = keptLines
		if err := urconfig.SaveLines(p.URDir, lf); err != nil {
			return fmt.Errorf("更新 %s 失败: %w", urconfig.Paths(p.URDir).Lines, err)
		}
		if p.Prune {
			notifyGatewayReload(rt.APIAddr)
		}
	}

	if p.JSONOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(outcomes)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "状态\t出口ID\tHTTP\t延迟\t落地IP\t说明")
	for _, o := range outcomes {
		st := "FAIL"
		if o.OK {
			st = "PASS"
		}
		ipCol := o.EgressIP
		if ipCol == "" {
			ipCol = "-"
		} else if o.FraudScore != nil {
			ipCol = fmt.Sprintf("%s(%d分)", ipCol, *o.FraudScore)
		}
		desc := o.Name
		if !o.OK && o.Err != "" {
			desc = fmt.Sprintf("%s [err: %s]", desc, o.Err)
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%dms\t%s\t%s\n", st, o.ID, o.HTTPCode, o.MS, ipCol, desc)
	}
	_ = tw.Flush()

	if testingNodeMode {
		if passed == len(outcomes) {
			fmt.Fprintf(w, "\n节点 %s 家宽链路验收通过 (%d/%d)\n", p.NodeTag, passed, len(outcomes))
		} else {
			return fmt.Errorf("节点 %s 家宽链路测试失败", p.NodeTag)
		}
		return nil
	}

	fmt.Fprintf(w, "\nXray 内核验收完成: %d/%d 通过", passed, len(outcomes))
	if p.Prune {
		fmt.Fprintf(w, "（已清理失效节点，当前剩余 %d 条）", len(lf.Lines))
	}
	fmt.Fprintln(w)
	return nil
}
