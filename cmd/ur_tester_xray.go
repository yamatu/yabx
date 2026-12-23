//go:build xray

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdnet "net"
	"net/http"
	"strconv"
	"strings"
	"time"

	_ "github.com/InazumaV/V2bX/core/xray"
	xnet "github.com/xtls/xray-core/common/net"
	xraycore "github.com/xtls/xray-core/core"
	coreConf "github.com/xtls/xray-core/infra/conf"
)

func urKernelAvailable() (string, bool) {
	return "xray " + xraycore.Version(), true
}

// probeViaXrayKernel builds an in-process Xray-core instance with a single
// SOCKS5 outbound pointing at v2bx-ur and executes real HTTP requests through
// core.Dial (no external sing-box binary, no curl, no temporary listening port).
func probeViaXrayKernel(ctx context.Context, opts urTestTarget) urTestOutcome {
	out := urTestOutcome{
		ID:       opts.LineID,
		Expected: opts.ExpectedIP,
		Name:     opts.Name,
	}

	host, portStr, err := stdnet.SplitHostPort(strings.TrimSpace(opts.SocksAddr))
	if err != nil {
		out.Err = fmt.Sprintf("invalid socks addr %q: %v", opts.SocksAddr, err)
		return out
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		out.Err = fmt.Sprintf("invalid socks port %q", portStr)
		return out
	}

	serverObj := map[string]any{
		"address": host,
		"port":    port,
	}
	if strings.TrimSpace(opts.LineID) != "" || opts.SocksPass != "" {
		serverObj["users"] = []map[string]any{
			{
				"user":  strings.TrimSpace(opts.LineID),
				"pass":  opts.SocksPass,
				"level": 0,
			},
		}
	}
	rawSettings, err := json.Marshal(map[string]any{"servers": []any{serverObj}})
	if err != nil {
		out.Err = err.Error()
		return out
	}
	settings := json.RawMessage(rawSettings)

	xcfg := &coreConf.Config{
		LogConfig: &coreConf.LogConfig{
			LogLevel: "none",
		},
		OutboundConfigs: []coreConf.OutboundDetourConfig{
			{
				Protocol: "socks",
				Tag:      "ur-test",
				Settings: &settings,
			},
		},
	}
	pb, err := xcfg.Build()
	if err != nil {
		out.Err = fmt.Sprintf("build xray test instance: %v", err)
		return out
	}
	inst, err := xraycore.New(pb)
	if err != nil {
		out.Err = fmt.Sprintf("create xray test instance: %v", err)
		return out
	}
	if err := inst.Start(); err != nil {
		_ = inst.Close()
		out.Err = fmt.Sprintf("start xray test instance: %v", err)
		return out
	}
	defer inst.Close()

	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(dctx context.Context, network, addr string) (stdnet.Conn, error) {
			dest, err := xnet.ParseDestination(network + ":" + addr)
			if err != nil {
				return nil, err
			}
			return xraycore.Dial(dctx, inst, dest)
		},
	}
	defer tr.CloseIdleConnections()

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	hc := &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}

	targetURL := strings.TrimSpace(opts.TargetURL)
	if targetURL == "" {
		targetURL = defaultTestTargetURL
	}

	// Up to 2 attempts for connectivity check (matching verify_sub.py retry).
	var lastErr error
	var lastCode int
	var elapsed int64
	for attempt := 0; attempt < 2; attempt++ {
		t0 := time.Now()
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		req, reqErr := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
		if reqErr != nil {
			cancel()
			out.Err = reqErr.Error()
			return out
		}
		req.Header.Set("User-Agent", "V2bX-Xray-Tester/1.0")
		resp, err := hc.Do(req)
		elapsed = time.Since(t0).Milliseconds()
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		lastCode = resp.StatusCode
		if resp.StatusCode == http.StatusNoContent || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
			out.OK = true
			out.HTTPCode = resp.StatusCode
			out.MS = elapsed
			break
		}
		lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	if !out.OK {
		out.HTTPCode = lastCode
		out.MS = elapsed
		if lastErr != nil {
			out.Err = lastErr.Error()
		} else {
			out.Err = "connectivity check failed"
		}
		return out
	}

	if opts.CheckIP {
		ip, fraud, err := fetchEgressIP(ctx, hc, opts.IPCheckURL, timeout)
		if err == nil {
			out.EgressIP = ip
			out.FraudScore = fraud
		}
	}

	return out
}

func fetchEgressIP(ctx context.Context, hc *http.Client, customURL string, timeout time.Duration) (string, *int, error) {
	urls := []string{"https://my.ippure.com/v1/info", "https://api.ipify.org?format=json"}
	if strings.TrimSpace(customURL) != "" {
		urls = []string{strings.TrimSpace(customURL)}
	}
	for _, u := range urls {
		rctx, cancel := context.WithTimeout(ctx, timeout)
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("User-Agent", "curl/8.5.0")
		resp, err := hc.Do(req)
		cancel()
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(body, &data); err != nil {
			continue
		}
		ip, _ := data["ip"].(string)
		if strings.TrimSpace(ip) == "" {
			continue
		}
		var fraud *int
		if fv, ok := data["fraudScore"].(float64); ok {
			fi := int(fv)
			fraud = &fi
		}
		return strings.TrimSpace(ip), fraud, nil
	}
	return "", nil, errors.New("egress IP lookup failed")
}
