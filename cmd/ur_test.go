//go:build xray

package cmd

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/common/urconfig"
)

func startCmdMockSocks5(t *testing.T, wantUser, wantPass string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

				var hdr [2]byte
				if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 5 {
					return
				}
				methods := make([]byte, hdr[1])
				_, _ = io.ReadFull(conn, methods)
				_, _ = conn.Write([]byte{5, 2})

				var uh [2]byte
				if _, err := io.ReadFull(conn, uh[:]); err != nil {
					return
				}
				u := make([]byte, uh[1])
				_, _ = io.ReadFull(conn, u)
				var pl [1]byte
				_, _ = io.ReadFull(conn, pl[:])
				p := make([]byte, pl[0])
				_, _ = io.ReadFull(conn, p)
				if string(u) != wantUser || string(p) != wantPass {
					_, _ = conn.Write([]byte{1, 1})
					return
				}
				_, _ = conn.Write([]byte{1, 0})

				var req [4]byte
				if _, err := io.ReadFull(conn, req[:]); err != nil || req[1] != 1 {
					return
				}
				var host string
				switch req[3] {
				case 1:
					var ip [4]byte
					_, _ = io.ReadFull(conn, ip[:])
					host = net.IP(ip[:]).String()
				case 3:
					var dl [1]byte
					_, _ = io.ReadFull(conn, dl[:])
					d := make([]byte, dl[0])
					_, _ = io.ReadFull(conn, d)
					host = string(d)
				case 4:
					var ip [16]byte
					_, _ = io.ReadFull(conn, ip[:])
					host = net.IP(ip[:]).String()
				default:
					return
				}
				var pb [2]byte
				_, _ = io.ReadFull(conn, pb[:])
				port := binary.BigEndian.Uint16(pb[:])

				up, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))), 3*time.Second)
				if err != nil {
					_, _ = conn.Write([]byte{5, 1, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				_ = conn.SetDeadline(time.Time{})

				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()
	return ln.Addr().String()
}

func TestURCLIAndXrayKernelTester(t *testing.T) {
	// Local HTTP server simulating gstatic generate_204 and IPPure JSON info.
	mux := http.NewServeMux()
	mux.HandleFunc("/generate_204", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/ip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ip":         "73.99.88.77",
			"fraudScore": 3,
		})
	})
	httpSrv := httptest.NewServer(mux)
	t.Cleanup(httpSrv.Close)

	socksAddr := startCmdMockSocks5(t, "us-1", "pass123")

	tmp := t.TempDir()
	urDir := filepath.Join(tmp, "ur")
	cfgPath := filepath.Join(tmp, "config.json")

	// Config with JSON5 comment + one Xray node and one Sing node.
	cfgJSON := `{
		// user comment
		"Cores": [{"Type": "xray"}, {"Type": "sing"}],
		"Nodes": [
			{"Name": "xray-us", "Core": "xray", "ApiHost": "https://p.example", "ApiKey": "k", "NodeID": 1, "NodeType": "vless"},
			{"Name": "sing-naive", "Core": "sing", "ApiHost": "https://p.example", "ApiKey": "k", "NodeID": 2, "NodeType": "naive"}
		]
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := urconfig.SaveRuntime(urDir, &urconfig.RuntimeConfig{
		SocksAddr: socksAddr,
		SocksPass: "pass123",
	}); err != nil {
		t.Fatal(err)
	}
	fraud := 4
	if err := urconfig.SaveLines(urDir, &urconfig.LinesFile{
		Lines: []urconfig.Line{
			{ID: "us-1", ProviderID: "p1", Name: "🇺🇸 美国-LA-Comcast-家宽4分", Country: "US", IP: "73.99.88.77", Kind: urconfig.KindResidential, Fraud: &fraud, MS: 200},
			{ID: "jp-bad", ProviderID: "p2", Name: "🇯🇵 日本-Tokyo-Bad", Country: "JP", IP: "1.2.3.4", Kind: urconfig.KindDatacenter, MS: 500},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Bind Xray node in domains mode with custom preset + custom domain.
	var out bytes.Buffer
	if err := runURBind(&out, urBindParams{
		ConfigPath: cfgPath,
		URDir:      urDir,
		NodeTarget: "xray-us",
		LineID:     "us-1",
		Mode:       "domains",
		Preset:     "ai",
		DomainsCSV: "custom.example.com",
		FailClosed: true,
		BlockQUIC:  true,
	}); err != nil {
		t.Fatalf("runURBind: %v", err)
	}
	if !strings.Contains(out.String(), "域名分流") {
		t.Fatalf("unexpected bind output: %s", out.String())
	}

	// Non-xray node must be rejected cleanly.
	if err := runURBind(&out, urBindParams{
		ConfigPath: cfgPath,
		URDir:      urDir,
		NodeTarget: "sing-naive",
		LineID:     "us-1",
		Mode:       "all",
	}); err == nil {
		t.Fatal("expected binding non-xray node to fail")
	}

	// 2. Customize domains for xray-us.
	out.Reset()
	if err := runURDomains(&out, urDir, "add", "xray-us", "extra.test.org", ""); err != nil {
		t.Fatalf("runURDomains add: %v", err)
	}
	bf, _ := urconfig.LoadBindings(urDir)
	doms := bf.EffectiveDomains(bf.Nodes["xray-us"])
	foundExtra := false
	for _, d := range doms {
		if d == "extra.test.org" {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatalf("extra.test.org not saved in node domains: %v", doms)
	}

	// 3. Test using V2bX's built-in Xray kernel (us-1 passes, jp-bad fails auth -> pruned!).
	out.Reset()
	if err := runURTest(context.Background(), &out, urTestParams{
		URDir:      urDir,
		TargetURL:  httpSrv.URL + "/generate_204",
		IPCheckURL: httpSrv.URL + "/ip",
		Workers:    2,
		Timeout:    5 * time.Second,
		Prune:      true,
		CheckIP:    true,
	}); err != nil {
		t.Fatalf("runURTest: %v", err)
	}
	if !strings.Contains(out.String(), "PASS") || !strings.Contains(out.String(), "73.99.88.77") {
		t.Fatalf("unexpected test output:\n%s", out.String())
	}

	// Verify lines.json was updated and failed line pruned.
	lf, err := urconfig.LoadLines(urDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(lf.Lines) != 1 || lf.Lines[0].ID != "us-1" || !lf.Lines[0].Verified || lf.Lines[0].VerifiedIP != "73.99.88.77" {
		t.Fatalf("unexpected lines after prune: %+v", lf.Lines)
	}

	// 4. Test by bound node tag.
	out.Reset()
	if err := runURTest(context.Background(), &out, urTestParams{
		URDir:      urDir,
		NodeTag:    "xray-us",
		TargetURL:  httpSrv.URL + "/generate_204",
		IPCheckURL: httpSrv.URL + "/ip",
		Timeout:    5 * time.Second,
		CheckIP:    true,
	}); err != nil {
		t.Fatalf("runURTest --node: %v", err)
	}
	if !strings.Contains(out.String(), "验收通过") {
		t.Fatalf("unexpected node test output:\n%s", out.String())
	}

	// 5. Unbind.
	out.Reset()
	if err := runURUnbind(&out, urDir, "xray-us"); err != nil {
		t.Fatalf("runURUnbind: %v", err)
	}
	bf2, _ := urconfig.LoadBindings(urDir)
	if bf2.LookupNodeBinding("xray-us") != nil {
		t.Fatal("expected xray-us to be unbound")
	}
}
