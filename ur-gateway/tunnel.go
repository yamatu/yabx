package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	connect "github.com/urnetwork/connect/v2026"
	"github.com/urnetwork/connect/v2026/protocol"
)

type activeLine struct {
	meta   Line
	pid    connect.Id
	tun    *connect.Tun
	dest   connect.MultiHopId
	cancel context.CancelFunc
}

type quietLogger struct{ verbose bool }
type quietVerbose bool

func (v quietVerbose) Enabled() bool { return bool(v) }
func (v quietVerbose) Info(args ...any) {
	if v {
		fmt.Println(args...)
	}
}
func (v quietVerbose) Infof(f string, args ...any) {
	if v {
		fmt.Printf(f+"\n", args...)
	}
}
func (l quietLogger) Info(args ...any) {
	if l.verbose {
		fmt.Println(args...)
	}
}
func (l quietLogger) Infof(f string, args ...any) {
	if l.verbose {
		fmt.Printf(f+"\n", args...)
	}
}
func (l quietLogger) Warningf(f string, args ...any) {
	if l.verbose {
		fmt.Printf("WARN: "+f+"\n", args...)
	}
}
func (l quietLogger) Errorf(f string, args ...any)  { fmt.Printf("ERR: "+f+"\n", args...) }
func (l quietLogger) V(level int32) connect.Verbose { return quietVerbose(l.verbose && level <= 1) }

func loadOrCreateInstanceID(path string) (connect.Id, error) {
	if data, err := os.ReadFile(path); err == nil {
		var st StateFile
		if json.Unmarshal(data, &st) == nil && st.InstanceID != "" {
			if id, err := connect.ParseId(st.InstanceID); err == nil {
				return id, nil
			}
		}
	}
	id := connect.NewId()
	if err := writeJSONAtomic(path, StateFile{InstanceID: id.String()}, 0o600); err != nil {
		return id, err
	}
	return id, nil
}

type urGateway struct {
	ctx       context.Context
	client    *connect.Client
	transport *connect.PlatformTransport
	unsub     func()

	mu        sync.RWMutex
	byID      map[string]*activeLine
	byPID     map[connect.Id]*activeLine
	failUntil map[string]time.Time
}

func startURGateway(ctx context.Context, paths urPaths, verbose bool) (*urGateway, error) {
	jwtBytes, err := os.ReadFile(paths.JWT)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w (run `v2bx-ur init` first)", paths.JWT, err)
	}
	byJwt := strings.TrimSpace(string(jwtBytes))
	parsed, err := connect.ParseByJwtUnverified(byJwt)
	if err != nil {
		return nil, fmt.Errorf("parse client.jwt: %w", err)
	}
	instanceID, err := loadOrCreateInstanceID(paths.State)
	if err != nil {
		return nil, fmt.Errorf("load state.json: %w", err)
	}
	fmt.Printf("v2bx-ur client_id=%s instance_id=%s\n", parsed.ClientId, instanceID)

	strategy := connect.NewClientStrategyWithDefaults(ctx)
	oob := connect.NewApiOutOfBandControl(ctx, strategy, byJwt, defaultAPIURL)
	cs := connect.DefaultClientSettings()
	cs.Log = quietLogger{verbose: verbose}
	client := connect.NewClient(ctx, parsed.ClientId, oob, cs)

	ackCh := make(chan error, 1)
	client.ContractManager().SetProvideModesWithReturnTrafficWithAckCallback(
		map[protocol.ProvideMode]bool{},
		func(err error) {
			select {
			case ackCh <- err:
			default:
			}
		},
	)

	auth := &connect.ClientAuth{
		ByJwt:      byJwt,
		InstanceId: instanceID,
		AppVersion: "1.0.0-v2bx-ur",
	}
	ts := connect.DefaultPlatformTransportSettings()
	ts.Log = quietLogger{verbose: verbose}
	transport := connect.NewPlatformTransport(client.Ctx(), strategy, client.RouteManager(), defaultConnectURL, auth, ts)

	g := &urGateway{
		ctx:       ctx,
		client:    client,
		transport: transport,
		byID:      make(map[string]*activeLine),
		byPID:     make(map[connect.Id]*activeLine),
		failUntil: make(map[string]time.Time),
	}
	g.unsub = client.AddReceiveCallback(g.handleReceive)

	select {
	case err := <-ackCh:
		fmt.Printf("return_traffic_ack err=%v\n", err)
	case <-time.After(8 * time.Second):
		fmt.Println("return_traffic_ack timeout (continuing)")
	case <-ctx.Done():
		g.Close()
		return nil, ctx.Err()
	}

	return g, nil
}

func (g *urGateway) Close() {
	g.mu.Lock()
	lines := make([]*activeLine, 0, len(g.byID))
	for _, al := range g.byID {
		lines = append(lines, al)
	}
	g.byID = make(map[string]*activeLine)
	g.byPID = make(map[connect.Id]*activeLine)
	g.mu.Unlock()

	for _, al := range lines {
		al.cancel()
		_ = al.tun.Close()
	}
	if g.unsub != nil {
		g.unsub()
	}
	if g.transport != nil {
		g.transport.Close()
	}
	if g.client != nil {
		g.client.Close()
	}
}

func (g *urGateway) addLine(line Line) (*activeLine, error) {
	pid, err := connect.ParseId(line.ProviderID)
	if err != nil {
		return nil, fmt.Errorf("line %s bad provider_id: %w", line.ID, err)
	}
	lctx, lcancel := context.WithCancel(g.ctx)
	ts := connect.DefaultTunSettings()
	ts.DialRace = 1
	ts.DisableIpv6 = true
	tun, err := connect.CreateTun(lctx, ts)
	if err != nil {
		lcancel()
		return nil, fmt.Errorf("line %s CreateTun: %w", line.ID, err)
	}
	al := &activeLine{
		meta:   line,
		pid:    pid,
		tun:    tun,
		dest:   connect.RequireMultiHopId(pid),
		cancel: lcancel,
	}
	idKey := strings.ToLower(strings.TrimSpace(line.ID))
	g.mu.Lock()
	g.byID[idKey] = al
	g.byPID[pid] = al
	g.mu.Unlock()

	go func() {
		for {
			pkt, err := tun.Read()
			if err != nil {
				return
			}
			frame := &protocol.Frame{
				MessageType:  protocol.MessageType_IpIpPacketToProvider,
				MessageBytes: pkt,
				Raw:          true,
			}
			g.client.SendMultiHopWithTimeoutDetailed(frame, al.dest, nil, 5*time.Second)
		}
	}()
	return al, nil
}

func (g *urGateway) removeLine(id string) {
	idKey := strings.ToLower(strings.TrimSpace(id))
	g.mu.Lock()
	al := g.byID[idKey]
	if al != nil {
		delete(g.byID, idKey)
		if g.byPID[al.pid] == al {
			delete(g.byPID, al.pid)
		}
		delete(g.failUntil, idKey)
	}
	g.mu.Unlock()
	if al != nil {
		al.cancel()
		_ = al.tun.Close()
	}
}

func (g *urGateway) warmup(al *activeLine) {
	pingFrame := &protocol.Frame{
		MessageType: protocol.MessageType_IpIpPing,
		Raw:         true,
	}
	g.client.SendMultiHopWithTimeoutDetailed(pingFrame, al.dest, nil, 3*time.Second)
}

func (g *urGateway) handleReceive(source connect.TransferPath, frames []*protocol.Frame, peer connect.Peer) {
	g.mu.RLock()
	al := g.byPID[source.SourceId]
	g.mu.RUnlock()
	if al == nil {
		return
	}
	for _, frame := range frames {
		if frame.MessageType != protocol.MessageType_IpIpPacketFromProvider {
			continue
		}
		var pkt []byte
		if frame.Raw {
			pkt = frame.MessageBytes
		} else {
			msg, err := connect.FromFrame(frame)
			if err != nil {
				continue
			}
			if ipMsg, ok := msg.(*protocol.IpPacketFromProvider); ok && ipMsg.IpPacket != nil {
				pkt = ipMsg.IpPacket.PacketBytes
			}
		}
		if len(pkt) == 0 {
			continue
		}
		_, _ = al.tun.Write(pkt)
	}
}

// ReloadLines syncs active tunnels with lines.json without dropping unchanged providers.
func (g *urGateway) ReloadLines(linesPath string) (int, error) {
	lf, err := loadLinesFile(linesPath)
	if err != nil {
		return 0, err
	}

	desired := make(map[string]Line, len(lf.Lines))
	for _, l := range lf.Lines {
		if strings.TrimSpace(l.ID) == "" || strings.TrimSpace(l.ProviderID) == "" {
			continue
		}
		desired[strings.ToLower(strings.TrimSpace(l.ID))] = l
	}

	// Identify lines to remove or recreate.
	g.mu.RLock()
	var toRemove []string
	var unchanged []string
	for id, al := range g.byID {
		want, ok := desired[id]
		if !ok || want.ProviderID != al.meta.ProviderID {
			toRemove = append(toRemove, id)
		} else {
			unchanged = append(unchanged, id)
		}
	}
	g.mu.RUnlock()

	for _, id := range toRemove {
		g.removeLine(id)
	}

	// Update metadata on unchanged lines.
	g.mu.Lock()
	for _, id := range unchanged {
		if al := g.byID[id]; al != nil {
			al.meta = desired[id]
		}
	}
	g.mu.Unlock()

	// Add newly appearing lines.
	for id, l := range desired {
		g.mu.RLock()
		_, exists := g.byID[id]
		g.mu.RUnlock()
		if exists {
			continue
		}
		al, err := g.addLine(l)
		if err != nil {
			fmt.Fprintf(os.Stderr, "skip line %s: %v\n", l.ID, err)
			continue
		}
		g.warmup(al)
	}

	g.mu.RLock()
	n := len(g.byID)
	g.mu.RUnlock()
	return n, nil
}

func (g *urGateway) Stats() (total, res, isp, dc int, lines []Line) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	lines = make([]Line, 0, len(g.byID))
	for _, al := range g.byID {
		lines = append(lines, al.meta)
		total++
		switch al.meta.Kind {
		case kindResidential:
			res++
		case kindISP:
			isp++
		default:
			dc++
		}
	}
	sort.Slice(lines, func(i, j int) bool {
		if kindRank(lines[i].Kind) != kindRank(lines[j].Kind) {
			return kindRank(lines[i].Kind) < kindRank(lines[j].Kind)
		}
		return lines[i].ID < lines[j].ID
	})
	return
}

func (g *urGateway) DialTarget(ctx context.Context, lineTarget, addr string) (net.Conn, error) {
	key := strings.ToLower(strings.TrimSpace(lineTarget))
	if key == "" {
		key = autoResID
	}

	// Fail-closed residential failover pool: auto-res or auto-res-<cc>.
	if key == autoResID || strings.HasPrefix(key, autoResCCPrefix) {
		ccFilter := ""
		if strings.HasPrefix(key, autoResCCPrefix) {
			ccFilter = strings.ToUpper(strings.TrimPrefix(key, autoResCCPrefix))
		}
		return g.dialResidentialPool(ctx, ccFilter, addr)
	}

	g.mu.RLock()
	al := g.byID[key]
	g.mu.RUnlock()
	if al == nil {
		return nil, fmt.Errorf("unknown line %q", lineTarget)
	}
	conn, err := al.tun.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, formatLineError(al.meta.ID, err)
	}
	return conn, nil
}

func (g *urGateway) dialResidentialPool(ctx context.Context, ccFilter, addr string) (net.Conn, error) {
	now := time.Now()
	type cand struct {
		al         *activeLine
		inCooldown bool
		fraud      int
	}

	g.mu.RLock()
	cands := make([]cand, 0, len(g.byID))
	for id, al := range g.byID {
		if al.meta.Kind != kindResidential {
			continue
		}
		if ccFilter != "" && !strings.EqualFold(al.meta.Country, ccFilter) {
			continue
		}
		f := 99
		if al.meta.Fraud != nil {
			f = *al.meta.Fraud
		}
		cd := now.Before(g.failUntil[id])
		cands = append(cands, cand{al: al, inCooldown: cd, fraud: f})
	}
	g.mu.RUnlock()

	if len(cands) == 0 {
		return nil, errors.New("residential pool empty (fail-closed)")
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].inCooldown != cands[j].inCooldown {
			return !cands[i].inCooldown
		}
		if cands[i].al.meta.Verified != cands[j].al.meta.Verified {
			return cands[i].al.meta.Verified
		}
		if cands[i].fraud != cands[j].fraud {
			return cands[i].fraud < cands[j].fraud
		}
		return cands[i].al.meta.MS < cands[j].al.meta.MS
	})

	maxAttempts := 3
	if len(cands) < maxAttempts {
		maxAttempts = len(cands)
	}

	var lastErr error
	for i := 0; i < maxAttempts; i++ {
		al := cands[i].al
		attemptCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		conn, err := al.tun.DialContext(attemptCtx, "tcp", addr)
		cancel()
		if err == nil {
			g.mu.Lock()
			delete(g.failUntil, strings.ToLower(al.meta.ID))
			g.mu.Unlock()
			return conn, nil
		}
		lastErr = err
		g.mu.Lock()
		g.failUntil[strings.ToLower(al.meta.ID)] = time.Now().Add(30 * time.Second)
		g.mu.Unlock()
	}
	return nil, fmt.Errorf("all residential pool attempts failed (fail-closed): %w", lastErr)
}

func probeOne(ctx context.Context, al *activeLine, timeout time.Duration) ProbeResult {
	t0 := time.Now()
	out := ProbeResult{
		ProviderID: al.meta.ProviderID,
		Country:    al.meta.Country,
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = al.tun.DialContext
	tr.DisableKeepAlives = true
	hc := &http.Client{Transport: tr, Timeout: timeout}
	defer tr.CloseIdleConnections()

	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(pctx, http.MethodGet, "https://my.ippure.com/v1/info", nil)
	req.Header.Set("User-Agent", "curl/8.5.0")
	resp, err := hc.Do(req)
	if err == nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		_ = resp.Body.Close()
		var d map[string]any
		if resp.StatusCode == 200 && json.Unmarshal(body, &d) == nil && asString(d["ip"]) != "" {
			out.OK = true
			out.IP = asString(d["ip"])
			out.IPPure = d
			out.MS = time.Since(t0).Milliseconds()
			return out
		}
	}

	pctx2, cancel2 := context.WithTimeout(ctx, timeout)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(pctx2, http.MethodGet, "https://api.ipify.org?format=json", nil)
	resp2, err2 := hc.Do(req2)
	if err2 != nil {
		out.Err = err2.Error()
		out.MS = time.Since(t0).Milliseconds()
		return out
	}
	body2, _ := io.ReadAll(io.LimitReader(resp2.Body, 4096))
	_ = resp2.Body.Close()
	var d2 struct {
		IP string `json:"ip"`
	}
	if json.Unmarshal(body2, &d2) != nil || d2.IP == "" {
		out.Err = fmt.Sprintf("ipify status=%d body=%s", resp2.StatusCode, strings.TrimSpace(string(bytes.TrimSpace(body2))))
		out.MS = time.Since(t0).Milliseconds()
		return out
	}
	out.OK = true
	out.IP = d2.IP
	out.MS = time.Since(t0).Milliseconds()
	return out
}

func (g *urGateway) RunProbe(cands []ProbeCandidate, batchSize int, timeout time.Duration) []ProbeResult {
	if batchSize <= 0 {
		batchSize = 25
	}
	if timeout <= 0 {
		timeout = 14 * time.Second
	}
	fmt.Printf("[probe] start total=%d batch=%d timeout=%s\n", len(cands), batchSize, timeout)
	results := make([]ProbeResult, 0, len(cands))

	for i := 0; i < len(cands); i += batchSize {
		end := i + batchSize
		if end > len(cands) {
			end = len(cands)
		}
		batch := cands[i:end]
		fmt.Printf("[probe] batch %d..%d/%d\n", i+1, end, len(cands))
		var lines []*activeLine
		for _, c := range batch {
			id := c.ID
			if id == "" {
				id = c.ProviderID
			}
			al, err := g.addLine(Line{ID: id, ProviderID: c.ProviderID, Country: c.Country})
			if err != nil {
				results = append(results, ProbeResult{
					ProviderID: c.ProviderID,
					Country:    c.Country,
					Err:        err.Error(),
				})
				continue
			}
			lines = append(lines, al)
			g.warmup(al)
		}
		select {
		case <-time.After(2500 * time.Millisecond):
		case <-g.ctx.Done():
			for _, al := range lines {
				g.removeLine(al.meta.ID)
			}
			return results
		}

		var rmu sync.Mutex
		var wg sync.WaitGroup
		for _, al := range lines {
			wg.Add(1)
			go func(al *activeLine) {
				defer wg.Done()
				res := probeOne(g.ctx, al, timeout)
				rmu.Lock()
				results = append(results, res)
				rmu.Unlock()
				shortPID := al.meta.ProviderID
				if len(shortPID) > 8 {
					shortPID = shortPID[:8]
				}
				if res.OK {
					fmt.Printf("  OK   %-4s %-16s %4dms %s\n", res.Country, res.IP, res.MS, shortPID)
				} else {
					fmt.Printf("  FAIL %-4s %4dms %s err=%s\n", res.Country, res.MS, shortPID, res.Err)
				}
			}(al)
		}
		wg.Wait()
		for _, al := range lines {
			g.removeLine(al.meta.ID)
		}
	}

	okCount := 0
	for _, r := range results {
		if r.OK {
			okCount++
		}
	}
	fmt.Printf("[probe] done ok=%d/%d\n", okCount, len(results))
	return results
}
