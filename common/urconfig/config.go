package urconfig

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/InazumaV/V2bX/conf"
	"github.com/goccy/go-json"
)

const (
	EnvURDir = "V2BX_UR_DIR"

	DefaultBaseDir   = "/etc/V2bX/ur"
	DefaultSocksAddr = "127.0.0.1:10808"
	DefaultAPIAddr   = "127.0.0.1:10809"

	ModeAll     = "all"
	ModeDomains = "domains"

	KindResidential = "res"
	KindISP         = "isp"
	KindDatacenter  = "dc"

	AutoResID       = "auto-res"
	AutoResCCPrefix = "auto-res-"
)

// PresetGroup describes a selectable domain routing preset.
type PresetGroup struct {
	Key         string
	Title       string
	Description string
	Domains     []string
}

var (
	aiPresetDomains = []string{
		"openai.com",
		"chatgpt.com",
		"oaistatic.com",
		"oaiusercontent.com",
		"claude.ai",
		"anthropic.com",
		"gemini.google.com",
		"aistudio.google.com",
		"generativelanguage.googleapis.com",
		"perplexity.ai",
		"x.ai",
		"grok.com",
		"copilot.microsoft.com",
	}

	streamingPresetDomains = []string{
		"netflix.com",
		"nflxvideo.net",
		"disneyplus.com",
		"tiktok.com",
		"tiktokv.com",
		"spotify.com",
		"hulu.com",
		"max.com",
		"hbomax.com",
		"twitch.tv",
	}

	socialFinancePresetDomains = []string{
		"x.com",
		"twitter.com",
		"paypal.com",
		"stripe.com",
		"reddit.com",
		"instagram.com",
	}
)

// DomainPresets returns built-in domain rule presets for split routing mode.
func DomainPresets() []PresetGroup {
	combined := make([]string, 0, len(aiPresetDomains)+len(streamingPresetDomains)+len(socialFinancePresetDomains))
	combined = append(combined, aiPresetDomains...)
	combined = append(combined, streamingPresetDomains...)
	combined = append(combined, socialFinancePresetDomains...)

	aiStream := make([]string, 0, len(aiPresetDomains)+len(streamingPresetDomains))
	aiStream = append(aiStream, aiPresetDomains...)
	aiStream = append(aiStream, streamingPresetDomains...)

	return []PresetGroup{
		{
			Key:         "ai",
			Title:       "AI 服务",
			Description: "OpenAI / ChatGPT / Claude / Gemini / Perplexity / Grok / Copilot",
			Domains:     cloneStrings(aiPresetDomains),
		},
		{
			Key:         "streaming",
			Title:       "流媒体",
			Description: "Netflix / Disney+ / TikTok / Spotify / Hulu / Max / Twitch",
			Domains:     cloneStrings(streamingPresetDomains),
		},
		{
			Key:         "social-finance",
			Title:       "社交与支付",
			Description: "X(Twitter) / PayPal / Stripe / Reddit / Instagram",
			Domains:     cloneStrings(socialFinancePresetDomains),
		},
		{
			Key:         "ai+streaming",
			Title:       "AI + 流媒体",
			Description: "合并 AI 服务与流媒体域名",
			Domains:     aiStream,
		},
		{
			Key:         "all-preset",
			Title:       "AI + 流媒体 + 社交支付 (默认)",
			Description: "包含以上全部分流域名",
			Domains:     combined,
		},
	}
}

// DefaultDomains returns the default domain list for split routing mode.
func DefaultDomains() []string {
	presets := DomainPresets()
	return cloneStrings(presets[len(presets)-1].Domains)
}

// PresetDomains looks up a domain preset by key.
func PresetDomains(key string) ([]string, bool) {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, p := range DomainPresets() {
		if p.Key == k {
			return cloneStrings(p.Domains), true
		}
	}
	return nil, false
}

// DirPaths holds all file paths inside the URnetwork data directory.
type DirPaths struct {
	BaseDir  string
	Runtime  string
	Lines    string
	Bindings string
	APIKey   string
	JWT      string
	Client   string
	State    string
}

// DefaultDir returns the URnetwork data directory, honouring V2BX_UR_DIR.
func DefaultDir() string {
	if v := strings.TrimSpace(os.Getenv(EnvURDir)); v != "" {
		return v
	}
	return DefaultBaseDir
}

// Paths returns standard file locations under dir (or DefaultDir if empty).
func Paths(dir string) DirPaths {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultDir()
	}
	return DirPaths{
		BaseDir:  dir,
		Runtime:  filepath.Join(dir, "runtime.json"),
		Lines:    filepath.Join(dir, "lines.json"),
		Bindings: filepath.Join(dir, "bindings.json"),
		APIKey:   filepath.Join(dir, "api_key.txt"),
		JWT:      filepath.Join(dir, "client.jwt"),
		Client:   filepath.Join(dir, "client.json"),
		State:    filepath.Join(dir, "state.json"),
	}
}

// RuntimeConfig defines how V2bX connects to the local v2bx-ur companion gateway.
type RuntimeConfig struct {
	SocksAddr string `json:"socks_addr"`
	SocksPass string `json:"socks_pass"`
	APIAddr   string `json:"api_addr"`
}

// Line represents a single probed URnetwork exit node.
type Line struct {
	ID                string `json:"id"`
	ProviderID        string `json:"provider_id"`
	Name              string `json:"name"`
	Country           string `json:"country"`
	City              string `json:"city,omitempty"`
	ISP               string `json:"isp,omitempty"`
	IP                string `json:"ip,omitempty"`
	Kind              string `json:"kind"` // res | isp | dc
	Fraud             *int   `json:"fraud,omitempty"`
	MS                int64  `json:"ms,omitempty"`
	IPApiHosting      bool   `json:"ip_api_hosting,omitempty"`
	IPApiProxy        bool   `json:"ip_api_proxy,omitempty"`
	IPPureResidential bool   `json:"ippure_residential,omitempty"`
	Verified          bool   `json:"verified,omitempty"`
	VerifiedMS        int64  `json:"verified_ms,omitempty"`
	VerifiedIP        string `json:"verified_ip,omitempty"`
	VerifiedAt        string `json:"verified_at,omitempty"`
}

// LinesFile is stored at /etc/V2bX/ur/lines.json.
type LinesFile struct {
	UpdatedAt string `json:"updated_at,omitempty"`
	Lines     []Line `json:"lines"`
}

// NodeBinding describes how one V2bX Xray node uses URnetwork residential exits.
type NodeBinding struct {
	Enable     bool     `json:"enable"`
	LineID     string   `json:"line_id"`
	Mode       string   `json:"mode"` // "all" or "domains"
	Domains    []string `json:"domains,omitempty"`
	FailClosed bool     `json:"fail_closed"`
	BlockQUIC  bool     `json:"block_quic"`
	BlockUDP   bool     `json:"block_udp"`
}

// BindingsFile is stored at /etc/V2bX/ur/bindings.json.
type BindingsFile struct {
	DefaultDomains []string                `json:"default_domains"`
	Nodes          map[string]*NodeBinding `json:"nodes"`
}

// NormalizeMode validates and normalizes routing mode strings.
func NormalizeMode(mode string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", ModeAll, "global":
		return ModeAll, nil
	case ModeDomains, "domain", "split":
		return ModeDomains, nil
	default:
		return "", fmt.Errorf("unsupported residential mode %q (want %q or %q)", mode, ModeAll, ModeDomains)
	}
}

// CleanDomains trims, lowercases, deduplicates, and validates domain rules.
func CleanDomains(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r' || r == '\t' || r == ' '
		}) {
			rule := normalizeDomainRule(part)
			if rule == "" {
				continue
			}
			if _, ok := seen[rule]; ok {
				continue
			}
			seen[rule] = struct{}{}
			out = append(out, rule)
		}
	}
	return out
}

func normalizeDomainRule(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || strings.HasPrefix(s, "#") {
		return ""
	}
	switch {
	case strings.HasPrefix(s, "full:"):
		v := strings.Trim(strings.TrimPrefix(s, "full:"), ".")
		if v == "" {
			return ""
		}
		return "full:" + v
	case strings.HasPrefix(s, "keyword:"):
		v := strings.TrimSpace(strings.TrimPrefix(s, "keyword:"))
		if v == "" {
			return ""
		}
		return "keyword:" + v
	case strings.HasPrefix(s, "domain:"):
		v := strings.Trim(strings.TrimPrefix(s, "domain:"), ".")
		return v
	default:
		return strings.Trim(s, ".")
	}
}

// EffectiveDomains resolves the domain list applied when a node is in domains mode.
func (bf *BindingsFile) EffectiveDomains(nb *NodeBinding) []string {
	if nb != nil && len(nb.Domains) > 0 {
		return CleanDomains(nb.Domains)
	}
	if bf != nil && len(bf.DefaultDomains) > 0 {
		return CleanDomains(bf.DefaultDomains)
	}
	return DefaultDomains()
}

// LoadRuntime reads runtime.json. If the file does not exist, returns default config without error.
func LoadRuntime(dir string) (*RuntimeConfig, error) {
	p := Paths(dir).Runtime
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &RuntimeConfig{
				SocksAddr: DefaultSocksAddr,
				APIAddr:   DefaultAPIAddr,
			}, nil
		}
		return nil, err
	}
	rc := &RuntimeConfig{}
	if err := json.Unmarshal(data, rc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if strings.TrimSpace(rc.SocksAddr) == "" {
		rc.SocksAddr = DefaultSocksAddr
	}
	if strings.TrimSpace(rc.APIAddr) == "" {
		rc.APIAddr = DefaultAPIAddr
	}
	return rc, nil
}

// EnsureRuntime loads runtime.json, generating a random SOCKS5 password and persisting it if absent.
func EnsureRuntime(dir string) (*RuntimeConfig, error) {
	rc, err := LoadRuntime(dir)
	if err != nil {
		return nil, err
	}
	if rc.SocksPass != "" {
		if _, statErr := os.Stat(Paths(dir).Runtime); statErr == nil {
			return rc, nil
		}
	}
	if rc.SocksPass == "" {
		buf := make([]byte, 12)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("generate socks password: %w", err)
		}
		rc.SocksPass = hex.EncodeToString(buf)
	}
	if err := SaveRuntime(dir, rc); err != nil {
		return nil, err
	}
	return rc, nil
}

// SaveRuntime writes runtime.json atomically with 0600 permissions.
func SaveRuntime(dir string, rc *RuntimeConfig) error {
	return writeJSONAtomic(Paths(dir).Runtime, rc, 0o600)
}

// LoadLines reads lines.json. Missing file returns an empty LinesFile.
func LoadLines(dir string) (*LinesFile, error) {
	p := Paths(dir).Lines
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &LinesFile{Lines: []Line{}}, nil
		}
		return nil, err
	}
	var lf LinesFile
	if err := json.Unmarshal(data, &lf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if lf.Lines == nil {
		lf.Lines = []Line{}
	}
	return &lf, nil
}

// SaveLines writes lines.json atomically with 0600 permissions.
func SaveLines(dir string, lf *LinesFile) error {
	return writeJSONAtomic(Paths(dir).Lines, lf, 0o600)
}

// LoadBindings reads bindings.json. Missing file returns default empty bindings.
func LoadBindings(dir string) (*BindingsFile, error) {
	p := Paths(dir).Bindings
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &BindingsFile{
				DefaultDomains: DefaultDomains(),
				Nodes:          map[string]*NodeBinding{},
			}, nil
		}
		return nil, err
	}
	var bf BindingsFile
	if err := json.Unmarshal(data, &bf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if bf.Nodes == nil {
		bf.Nodes = map[string]*NodeBinding{}
	}
	if len(bf.DefaultDomains) == 0 {
		bf.DefaultDomains = DefaultDomains()
	}
	return &bf, nil
}

// SaveBindings writes bindings.json atomically with 0600 permissions.
func SaveBindings(dir string, bf *BindingsFile) error {
	if bf.Nodes == nil {
		bf.Nodes = map[string]*NodeBinding{}
	}
	if len(bf.DefaultDomains) == 0 {
		bf.DefaultDomains = DefaultDomains()
	} else {
		bf.DefaultDomains = CleanDomains(bf.DefaultDomains)
	}
	for k, nb := range bf.Nodes {
		if nb == nil {
			delete(bf.Nodes, k)
			continue
		}
		m, err := NormalizeMode(nb.Mode)
		if err != nil {
			return fmt.Errorf("node %s: %w", k, err)
		}
		nb.Mode = m
		nb.Domains = CleanDomains(nb.Domains)
	}
	return writeJSONAtomic(Paths(dir).Bindings, bf, 0o600)
}

// LookupNodeBinding returns the enabled binding for a node tag, or nil if unbound/disabled.
func (bf *BindingsFile) LookupNodeBinding(tag string) *NodeBinding {
	if bf == nil || len(bf.Nodes) == 0 {
		return nil
	}
	nb := bf.Nodes[tag]
	if nb == nil || !nb.Enable || strings.TrimSpace(nb.LineID) == "" {
		return nil
	}
	return nb
}

// FindLine returns a pointer to the line matching id (case-insensitive) or nil.
func (lf *LinesFile) FindLine(id string) *Line {
	if lf == nil {
		return nil
	}
	id = strings.ToLower(strings.TrimSpace(id))
	for i := range lf.Lines {
		if strings.ToLower(lf.Lines[i].ID) == id {
			return &lf.Lines[i]
		}
	}
	return nil
}

// IsValidLineTarget reports whether lineID is a valid concrete line ID or auto-res pool ID.
func (lf *LinesFile) IsValidLineTarget(lineID string) bool {
	id := strings.ToLower(strings.TrimSpace(lineID))
	if id == "" {
		return false
	}
	if id == AutoResID {
		return true
	}
	if strings.HasPrefix(id, AutoResCCPrefix) && len(id) == len(AutoResCCPrefix)+2 {
		return true
	}
	return lf.FindLine(id) != nil
}

// ResidentialCountries returns sorted unique ISO-2 country codes that have at least one residential line.
func (lf *LinesFile) ResidentialCountries() []string {
	if lf == nil {
		return nil
	}
	seen := make(map[string]struct{})
	for _, l := range lf.Lines {
		if l.Kind == KindResidential && l.Country != "" {
			seen[strings.ToUpper(l.Country)] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for cc := range seen {
		out = append(out, cc)
	}
	sort.Strings(out)
	return out
}

// DescribeLine returns a human-readable label for a concrete or virtual line ID.
func (lf *LinesFile) DescribeLine(lineID string) string {
	id := strings.ToLower(strings.TrimSpace(lineID))
	if id == "" {
		return "未指定"
	}
	if id == AutoResID {
		return "🏠 自动优选真家宽池 (fail-closed)"
	}
	if strings.HasPrefix(id, AutoResCCPrefix) {
		cc := strings.ToUpper(strings.TrimPrefix(id, AutoResCCPrefix))
		return fmt.Sprintf("🏠 %s 真家宽自动故障转移池 (fail-closed)", cc)
	}
	if l := lf.FindLine(id); l != nil {
		if l.Name != "" {
			return l.Name
		}
		return fmt.Sprintf("%s (%s)", l.ID, l.IP)
	}
	return fmt.Sprintf("%s (不在当前节点池)", lineID)
}

// NormalizeNodeType matches api/panel.New normalization so node tags are identical.
func NormalizeNodeType(nodeType string) string {
	t := strings.ToLower(strings.TrimSpace(nodeType))
	if t == "v2ray" {
		return "vmess"
	}
	return t
}

// NodeTag returns the exact runtime tag Controller assigns to a NodeConfig.
func NodeTag(nc conf.NodeConfig) string {
	if name := strings.TrimSpace(nc.Options.Name); name != "" {
		return name
	}
	return fmt.Sprintf("[%s]-%s:%d", nc.ApiConfig.APIHost, NormalizeNodeType(nc.ApiConfig.NodeType), nc.ApiConfig.NodeID)
}

var xraySupportedProtocols = map[string]bool{
	"vmess":       true,
	"vless":       true,
	"shadowsocks": true,
	"trojan":      true,
}

// NodeCoreType infers which core type ("xray", "sing", "hysteria2", or "") a node uses.
func NodeCoreType(nc conf.NodeConfig, cores []conf.CoreConfig) string {
	if cn := strings.TrimSpace(nc.Options.CoreName); cn != "" {
		for _, c := range cores {
			key := c.Name
			if key == "" {
				key = c.Type
			}
			if key == cn {
				return strings.ToLower(strings.TrimSpace(c.Type))
			}
		}
	}
	if ct := strings.ToLower(strings.TrimSpace(nc.Options.Core)); ct != "" {
		return ct
	}
	nt := NormalizeNodeType(nc.ApiConfig.NodeType)
	for _, c := range cores {
		typ := strings.ToLower(strings.TrimSpace(c.Type))
		if typ == "xray" && xraySupportedProtocols[nt] {
			return "xray"
		}
		if typ == "sing" {
			return "sing"
		}
		if typ == "hysteria2" && nt == "hysteria2" {
			return "hysteria2"
		}
	}
	return ""
}

// IsXrayNode reports whether a configured node runs on the xray core.
func IsXrayNode(nc conf.NodeConfig, cores []conf.CoreConfig) bool {
	return NodeCoreType(nc, cores) == "xray"
}

func cloneStrings(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func writeJSONAtomic(path string, v any, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", path, err)
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp for %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp for %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp for %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp for %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		// On Windows os.Rename fails if target exists; fall back safely.
		_ = os.Remove(path)
		if err2 := os.Rename(tmpName, path); err2 != nil {
			_ = os.Remove(tmpName)
			return fmt.Errorf("rename %s: %w", path, err2)
		}
	}
	return nil
}
