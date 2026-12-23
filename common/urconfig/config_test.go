package urconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/InazumaV/V2bX/conf"
)

func TestDomainMatcher(t *testing.T) {
	m := NewDomainMatcher([]string{
		"openai.com",
		"domain:claude.ai",
		"full:api.example.com",
		"keyword:gemini",
	})

	cases := []struct {
		host string
		want bool
	}{
		{"openai.com", true},
		{"api.openai.com", true},
		{"chat.api.openai.com", true},
		{"notopenai.com", false},
		{"CLAUDE.AI.", true},
		{"sub.claude.ai", true},
		{"api.example.com", true},
		{"sub.api.example.com", false},
		{"example.com", false},
		{"gemini.google.com", true},
		{"my-gemini-app.org", true},
		{"google.com", false},
		{"", false},
	}

	for _, tc := range cases {
		if got := m.Match(tc.host); got != tc.want {
			t.Errorf("Match(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestSaveAndLoadBindingsAndRuntime(t *testing.T) {
	dir := t.TempDir()

	rt, err := EnsureRuntime(dir)
	if err != nil {
		t.Fatalf("EnsureRuntime: %v", err)
	}
	if rt.SocksAddr != DefaultSocksAddr || rt.SocksPass == "" {
		t.Fatalf("unexpected runtime: %+v", rt)
	}
	rt2, err := EnsureRuntime(dir)
	if err != nil {
		t.Fatalf("EnsureRuntime second call: %v", err)
	}
	if rt2.SocksPass != rt.SocksPass {
		t.Fatalf("password regenerated: %q != %q", rt2.SocksPass, rt.SocksPass)
	}

	bf, err := LoadBindings(dir)
	if err != nil {
		t.Fatalf("LoadBindings missing: %v", err)
	}
	if len(bf.DefaultDomains) == 0 {
		t.Fatal("expected non-empty default domains")
	}

	bf.Nodes["node-1"] = &NodeBinding{
		Enable:     true,
		LineID:     "us-1",
		Mode:       "domains",
		Domains:    []string{" OpenAI.com, claude.ai ", "openai.com"},
		FailClosed: true,
		BlockQUIC:  true,
	}
	if err := SaveBindings(dir, bf); err != nil {
		t.Fatalf("SaveBindings: %v", err)
	}

	loaded, err := LoadBindings(dir)
	if err != nil {
		t.Fatalf("LoadBindings saved: %v", err)
	}
	nb := loaded.LookupNodeBinding("node-1")
	if nb == nil {
		t.Fatal("missing binding for node-1")
	}
	if nb.Mode != ModeDomains || len(nb.Domains) != 2 || nb.Domains[0] != "openai.com" || nb.Domains[1] != "claude.ai" {
		t.Fatalf("unexpected loaded binding: %+v", nb)
	}
	if _, err := os.Stat(filepath.Join(dir, "bindings.json")); err != nil {
		t.Fatalf("bindings.json not created: %v", err)
	}
}

func TestNodeTagAndXrayDetection(t *testing.T) {
	cores := []conf.CoreConfig{{Type: "xray"}, {Type: "sing"}}

	named := conf.NodeConfig{
		ApiConfig: conf.ApiConfig{APIHost: "https://p.example", NodeType: "vless", NodeID: 5},
		Options:   conf.Options{Name: "my-node", Core: "xray"},
	}
	if got := NodeTag(named); got != "my-node" {
		t.Fatalf("NodeTag(named) = %q, want my-node", got)
	}
	if !IsXrayNode(named, cores) {
		t.Fatal("expected named node to be xray")
	}

	unnamed := conf.NodeConfig{
		ApiConfig: conf.ApiConfig{APIHost: "https://p.example", NodeType: "V2Ray", NodeID: 7},
		Options:   conf.Options{},
	}
	if got := NodeTag(unnamed); got != "[https://p.example]-vmess:7" {
		t.Fatalf("NodeTag(unnamed) = %q", got)
	}
	if !IsXrayNode(unnamed, cores) {
		t.Fatal("expected unnamed v2ray node with xray core first to be xray")
	}

	singNode := conf.NodeConfig{
		ApiConfig: conf.ApiConfig{APIHost: "https://p.example", NodeType: "naive", NodeID: 9},
		Options:   conf.Options{Core: "sing"},
	}
	if IsXrayNode(singNode, cores) {
		t.Fatal("expected sing node not to be xray")
	}
}
