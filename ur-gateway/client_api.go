package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

var countryQueries = map[string][]string{
	"US": {"United States"},
	"JP": {"Japan"},
	"SG": {"Singapore"},
	"KR": {"South Korea", "Korea"},
	"TW": {"Taiwan"},
	"HK": {"Hong Kong"},
	"GB": {"United Kingdom"},
	"DE": {"Germany"},
	"FR": {"France"},
	"NL": {"Netherlands"},
	"CA": {"Canada"},
	"TR": {"Turkey"},
	"AU": {"Australia"},
	"CH": {"Switzerland"},
	"SE": {"Sweden"},
	"IT": {"Italy"},
	"ES": {"Spain"},
	"PL": {"Poland"},
	"BR": {"Brazil"},
	"IN": {"India"},
}

var countryFlag = map[string]string{
	"US": "🇺🇸", "JP": "🇯🇵", "SG": "🇸🇬", "KR": "🇰🇷", "HK": "🇭🇰",
	"TW": "🇹🇼", "GB": "🇬🇧", "DE": "🇩🇪", "FR": "🇫🇷", "NL": "🇳🇱",
	"CA": "🇨🇦", "TR": "🇹🇷", "AU": "🇦🇺", "CH": "🇨🇭", "SE": "🇸🇪",
	"IT": "🇮🇹", "ES": "🇪🇸", "PL": "🇵🇱", "BR": "🇧🇷", "IN": "🇮🇳",
}

var countryCN = map[string]string{
	"US": "美国", "JP": "日本", "SG": "新加坡", "KR": "韩国", "HK": "香港",
	"TW": "台湾", "GB": "英国", "DE": "德国", "FR": "法国", "NL": "荷兰",
	"CA": "加拿大", "TR": "土耳其", "AU": "澳大利亚", "CH": "瑞士", "SE": "瑞典",
	"IT": "意大利", "ES": "西班牙", "PL": "波兰", "BR": "巴西", "IN": "印度",
}

var dcKeywords = []string{
	"ionos", "oracle", "akamai", "linode", "hetzner", "digitalocean", "ovh", "vultr",
	"amazon", "aws", "google cloud", "microsoft", "azure", "cloudflare", "alibaba",
	"tencent", "contabo", "leaseweb", "choopa", "m247", "datacamp", "netcup",
	"deluxhost", "cloud server", "ngcs", "routerhosting", "arosscloud", "nuxoa",
	"iomart", "host", "vps", "server", "datacenter", "data center", "ravnix",
	"colocation", "rack", "cdn", "cloud", "global communication", "cogent", "gcore",
}

var nameCleanReplacements = [][2]string{
	{"DeutscheTeleko", "Telekom"},
	{"FranceTelecom", "Orange"},
	{"SocieteFrancai", "SFR"},
	{"OdidoNetherlan", "Odido"},
	{"Luminabroadban", "Lumina"},
	{"WebHorizonInte", "WebHorizon"},
	{"I-feng Mansion", "HK"},
	{"Elk Grove Village", "Chicago"},
	{"Chiyoda City", "Tokyo"},
	{"Frankfurt am Main", "Frankfurt"},
	{"HongKong-", "HKBN-"},
}

var ispStripRe = regexp.MustCompile(`(?i)\b(Ltd\.?|Limited|Inc\.?|LLC|GmbH|B\.V\.|AB|Co\.?|AG|SE|Corporation|Services|Service|Network|Technologies|Communications|Global|Managed|Online|End-User|trading as)\b`)
var multiSpaceRe = regexp.MustCompile(`\s+`)

func urAPIPost(ctx context.Context, path string, body any, token string) (map[string]any, int, error) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, defaultAPIURL+path, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if resp.StatusCode >= 400 {
			return nil, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return nil, resp.StatusCode, fmt.Errorf("decode %s response: %w", path, err)
	}
	if resp.StatusCode >= 400 {
		return parsed, resp.StatusCode, fmt.Errorf("HTTP %d: %v", resp.StatusCode, parsed)
	}
	return parsed, resp.StatusCode, nil
}

// initClient creates a non-hosted URnetwork client JWT (uses 0 hosted proxy slots).
func initClient(ctx context.Context, paths urPaths, apiKey, authCode, desc string, force bool) error {
	if _, err := os.Stat(paths.JWT); err == nil && !force {
		if _, rerr := ensureRuntime(paths); rerr != nil {
			return rerr
		}
		fmt.Printf("exists: %s (use --force to regenerate)\n", paths.JWT)
		return nil
	}

	apiKey = strings.TrimSpace(apiKey)
	authCode = strings.TrimSpace(authCode)

	if apiKey == "" && authCode != "" {
		r, _, err := urAPIPost(ctx, "/auth/code-login", map[string]any{"auth_code": authCode}, "")
		if err != nil {
			return fmt.Errorf("auth/code-login failed: %w", err)
		}
		jwt, _ := r["by_jwt"].(string)
		if jwt == "" {
			return fmt.Errorf("auth/code-login returned empty by_jwt")
		}
		rk, _, err := urAPIPost(ctx, "/account/api-key", map[string]any{}, jwt)
		if err != nil {
			return fmt.Errorf("account/api-key failed: %w", err)
		}
		for _, k := range []string{"api_key", "key", "urn_key"} {
			if s, _ := rk[k].(string); s != "" {
				apiKey = s
				break
			}
		}
		if apiKey == "" {
			apiKey = jwt
		}
		fmt.Println("exchanged auth_code for URnetwork credential")
	} else if apiKey == "" {
		if b, err := os.ReadFile(paths.APIKey); err == nil {
			apiKey = strings.TrimSpace(string(b))
		}
	}

	if apiKey == "" || strings.Contains(apiKey, "REPLACE_WITH_YOUR") {
		return errors.New("missing URnetwork credential: pass --api-key (or UR_API_KEY) or --auth-code")
	}

	if err := writeSecretFile(paths.APIKey, apiKey+"\n"); err != nil {
		return fmt.Errorf("save api_key: %w", err)
	}

	// Non-hosted client (NO proxy_config -> does not consume the Free 1-hosted-proxy slot).
	r, _, err := urAPIPost(ctx, "/network/auth-client", map[string]any{
		"description": desc,
		"device_spec": "v2bx-ur/1.0",
	}, apiKey)
	if err != nil {
		return fmt.Errorf("auth-client failed: %w", err)
	}
	clientID, _ := r["client_id"].(string)
	clientJWT, _ := r["by_client_jwt"].(string)
	if clientID == "" || clientJWT == "" {
		return fmt.Errorf("auth-client returned incomplete credentials")
	}

	if err := writeSecretFile(paths.JWT, clientJWT+"\n"); err != nil {
		return fmt.Errorf("save client.jwt: %w", err)
	}
	if err := writeJSONAtomic(paths.ClientJSON, map[string]string{
		"client_id":   clientID,
		"description": desc,
	}, 0o600); err != nil {
		return fmt.Errorf("save client.json: %w", err)
	}
	rc, err := ensureRuntime(paths)
	if err != nil {
		return fmt.Errorf("ensure runtime.json: %w", err)
	}

	fmt.Printf("OK created non-hosted client_id=%s\n", clientID)
	fmt.Printf("   saved %s (mode 600)\n", paths.JWT)
	fmt.Printf("   local socks5=%s api=%s\n", rc.SocksAddr, rc.APIAddr)
	return nil
}

type rawProvider struct {
	ClientID string
	Country  string
	Tier     int
	EstBPS   float64
}

func enumerateCountries(ctx context.Context, token string, countries []string, rounds, perCountryCap int) ([]ProbeCandidate, error) {
	if rounds <= 0 {
		rounds = 3
	}
	if perCountryCap <= 0 {
		perCountryCap = 20
	}
	var cands []ProbeCandidate
	seenPID := make(map[string]struct{})

	for _, rawCC := range countries {
		cc := strings.ToUpper(strings.TrimSpace(rawCC))
		if cc == "" {
			continue
		}
		queries, ok := countryQueries[cc]
		if !ok {
			queries = []string{cc}
		}

		var bestLocID string
		var bestPool int
		for _, q := range queries {
			r, _, err := urAPIPost(ctx, "/network/find-provider-locations", map[string]any{"query": q}, token)
			if err != nil {
				continue
			}
			locs, _ := r["locations"].([]any)
			for _, item := range locs {
				m, _ := item.(map[string]any)
				if m == nil || m["location_type"] != "country" {
					continue
				}
				lcc := strings.ToUpper(asString(m["country_code"]))
				lname := strings.ToLower(asString(m["name"]))
				if lcc != cc && !strings.Contains(lname, strings.ToLower(q)) {
					continue
				}
				pool := asInt(m["provider_count"])
				lid := asString(m["location_id"])
				if lid != "" && (bestLocID == "" || pool > bestPool) {
					bestLocID = lid
					bestPool = pool
				}
			}
			if bestLocID != "" {
				break
			}
		}
		if bestLocID == "" {
			fmt.Printf("[enum] %s: location not found\n", cc)
			continue
		}

		var provs []rawProvider
		localSeen := make(map[string]struct{})
		for round := 0; round < rounds; round++ {
			body := map[string]any{
				"specs":     []map[string]any{{"location_id": bestLocID}},
				"count":     20,
				"rank_mode": "quality",
			}
			if len(localSeen) > 0 {
				excl := make([]string, 0, len(localSeen))
				for pid := range localSeen {
					excl = append(excl, pid)
				}
				sort.Strings(excl)
				body["exclude_client_ids"] = excl
			}
			r, _, err := urAPIPost(ctx, "/network/find-providers2", body, token)
			if err != nil {
				break
			}
			batch, _ := r["providers"].([]any)
			added := 0
			for _, item := range batch {
				m, _ := item.(map[string]any)
				if m == nil {
					continue
				}
				pid := asString(m["client_id"])
				if pid == "" {
					continue
				}
				if _, dup := localSeen[pid]; dup {
					continue
				}
				localSeen[pid] = struct{}{}
				tier := asInt(m["tier"])
				if tier == 0 {
					tier = 99
				}
				provs = append(provs, rawProvider{
					ClientID: pid,
					Country:  cc,
					Tier:     tier,
					EstBPS:   asFloat(m["estimated_bytes_per_second"]),
				})
				added++
			}
			if added == 0 {
				break
			}
		}

		sort.Slice(provs, func(i, j int) bool {
			if provs[i].Tier != provs[j].Tier {
				return provs[i].Tier < provs[j].Tier
			}
			return provs[i].EstBPS > provs[j].EstBPS
		})

		kept := 0
		for _, p := range provs {
			if kept >= perCountryCap {
				break
			}
			if _, dup := seenPID[p.ClientID]; dup {
				continue
			}
			seenPID[p.ClientID] = struct{}{}
			cands = append(cands, ProbeCandidate{
				ID:         p.ClientID,
				ProviderID: p.ClientID,
				Country:    cc,
			})
			kept++
		}
		fmt.Printf("[enum] %s: pool=%d kept=%d\n", cc, bestPool, kept)
	}
	return cands, nil
}

type ipAPIItem struct {
	Status      string `json:"status"`
	CountryCode string `json:"countryCode"`
	RegionName  string `json:"regionName"`
	City        string `json:"city"`
	ISP         string `json:"isp"`
	Org         string `json:"org"`
	AS          string `json:"as"`
	Proxy       bool   `json:"proxy"`
	Hosting     bool   `json:"hosting"`
	Mobile      bool   `json:"mobile"`
	Query       string `json:"query"`
}

func batchIPAPI(ctx context.Context, ips []string) map[string]ipAPIItem {
	out := make(map[string]ipAPIItem, len(ips))
	hc := &http.Client{Timeout: 25 * time.Second}
	for i := 0; i < len(ips); i += 100 {
		end := i + 100
		if end > len(ips) {
			end = len(ips)
		}
		chunk := ips[i:end]
		b, _ := json.Marshal(chunk)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			"http://ip-api.com/batch?fields=status,countryCode,regionName,city,isp,org,as,proxy,hosting,mobile,query",
			bytes.NewReader(b))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "curl/8.5.0")
		resp, err := hc.Do(req)
		if err != nil {
			fmt.Printf("[warn] ip-api batch failed: %v\n", err)
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		var items []ipAPIItem
		if err := json.Unmarshal(raw, &items); err != nil {
			fmt.Printf("[warn] ip-api decode failed: %v\n", err)
			continue
		}
		for _, it := range items {
			if it.Status == "success" && it.Query != "" {
				out[it.Query] = it
			}
		}
	}
	return out
}

func shortISP(s string) string {
	if strings.TrimSpace(s) == "" {
		return "ISP"
	}
	s = ispStripRe.ReplaceAllString(s, "")
	s = multiSpaceRe.ReplaceAllString(s, " ")
	s = strings.Trim(s, " ,.-")
	words := strings.Fields(s)
	if len(words) == 0 {
		return "ISP"
	}
	joined := words[0]
	if len(words) > 1 {
		joined += words[1]
	}
	runes := []rune(joined)
	if len(runes) > 14 {
		runes = runes[:14]
	}
	return string(runes)
}

func kindRank(k string) int {
	switch k {
	case kindResidential:
		return 0
	case kindISP:
		return 1
	default:
		return 2
	}
}

func classifyAndSelect(results []ProbeResult, ipapiMap map[string]ipAPIItem, maxResPerCC, maxDCPerCC int) []Line {
	if maxResPerCC <= 0 {
		maxResPerCC = 4
	}
	if maxDCPerCC <= 0 {
		maxDCPerCC = 3
	}

	// Deduplicate by exit IP, keeping lowest latency.
	byIP := make(map[string]ProbeResult)
	for _, r := range results {
		if !r.OK || strings.TrimSpace(r.IP) == "" {
			continue
		}
		cur, exists := byIP[r.IP]
		if !exists || r.MS < cur.MS {
			byIP[r.IP] = r
		}
	}

	type classifiedItem struct {
		r         ProbeResult
		ip        string
		cc        string
		city      string
		isp       string
		kind      string
		fraud     *int
		tierLabel string
		hosting   bool
		proxy     bool
		isRes     bool
	}

	classified := make([]classifiedItem, 0, len(byIP))
	for _, r := range byIP {
		ipd := r.IPPure
		ia := ipapiMap[r.IP]

		cc := strings.ToUpper(firstNonEmpty(ia.CountryCode, asString(ipd["countryCode"]), r.Country, "US"))
		city := firstNonEmpty(ia.City, asString(ipd["city"]))
		ispRaw := firstNonEmpty(ia.ISP, asString(ipd["asOrganization"]))
		orgAll := strings.ToLower(ia.Org + " " + ispRaw + " " + asString(ipd["asOrganization"]))

		var fraudPtr *int
		if ipd != nil {
			if rawF, exists := ipd["fraudScore"]; exists && rawF != nil {
				fv := asInt(rawF)
				fraudPtr = &fv
			}
		}
		isRes := ipd != nil && asBool(ipd["isResidential"])
		hosting := ia.Hosting
		isProxy := ia.Proxy
		dcHit := false
		for _, kw := range dcKeywords {
			if strings.Contains(orgAll, kw) {
				dcHit = true
				break
			}
		}

		var kind, tierLabel string
		if isRes && !hosting && !isProxy && !dcHit && fraudPtr != nil && *fraudPtr <= 20 {
			kind = kindResidential
			tierLabel = fmt.Sprintf("家宽%d分", *fraudPtr)
		} else if !hosting && !dcHit && fraudPtr != nil && *fraudPtr <= 20 {
			kind = kindISP
			tierLabel = fmt.Sprintf("运营商%d分", *fraudPtr)
		} else {
			kind = kindDatacenter
			if fraudPtr != nil {
				tierLabel = fmt.Sprintf("机房%d分", *fraudPtr)
			} else {
				tierLabel = "机房"
			}
		}

		classified = append(classified, classifiedItem{
			r: r, ip: r.IP, cc: cc, city: city, isp: ispRaw,
			kind: kind, fraud: fraudPtr, tierLabel: tierLabel,
			hosting: hosting, proxy: isProxy, isRes: isRes,
		})
	}

	fraudVal := func(f *int) int {
		if f == nil {
			return 99
		}
		return *f
	}

	sort.Slice(classified, func(i, j int) bool {
		if kindRank(classified[i].kind) != kindRank(classified[j].kind) {
			return kindRank(classified[i].kind) < kindRank(classified[j].kind)
		}
		if fraudVal(classified[i].fraud) != fraudVal(classified[j].fraud) {
			return fraudVal(classified[i].fraud) < fraudVal(classified[j].fraud)
		}
		return classified[i].r.MS < classified[j].r.MS
	})

	ccRes := make(map[string]int)
	ccOther := make(map[string]int)
	var chosen []classifiedItem
	for _, c := range classified {
		if c.kind == kindResidential {
			if ccRes[c.cc] >= maxResPerCC {
				continue
			}
			ccRes[c.cc]++
			chosen = append(chosen, c)
		} else {
			if ccOther[c.cc] >= maxDCPerCC {
				continue
			}
			ccOther[c.cc]++
			chosen = append(chosen, c)
		}
	}

	seq := make(map[string]int)
	seenName := make(map[string]struct{})
	finalLines := make([]Line, 0, len(chosen))
	for _, c := range chosen {
		seq[c.cc]++
		lid := fmt.Sprintf("%s-%d", strings.ToLower(c.cc), seq[c.cc])
		flag := countryFlag[c.cc]
		if flag == "" {
			flag = "🌍"
		}
		cn := countryCN[c.cc]
		if cn == "" {
			cn = c.cc
		}
		cityPart := c.city
		if cityPart == "" {
			cityPart = c.cc
		}
		name := fmt.Sprintf("%s %s-%s-%s-%s", flag, cn, cityPart, shortISP(c.isp), c.tierLabel)
		for _, pair := range nameCleanReplacements {
			name = strings.ReplaceAll(name, pair[0], pair[1])
		}
		if _, dup := seenName[name]; dup {
			name = fmt.Sprintf("%s-%d", name, seq[c.cc])
		}
		seenName[name] = struct{}{}

		finalLines = append(finalLines, Line{
			ID:                lid,
			ProviderID:        c.r.ProviderID,
			Name:              name,
			Country:           c.cc,
			City:              c.city,
			ISP:               c.isp,
			IP:                c.ip,
			Kind:              c.kind,
			Fraud:             c.fraud,
			MS:                c.r.MS,
			IPApiHosting:      c.hosting,
			IPApiProxy:        c.proxy,
			IPPureResidential: c.isRes,
		})
	}

	sort.Slice(finalLines, func(i, j int) bool {
		if kindRank(finalLines[i].Kind) != kindRank(finalLines[j].Kind) {
			return kindRank(finalLines[i].Kind) < kindRank(finalLines[j].Kind)
		}
		if finalLines[i].Country != finalLines[j].Country {
			return finalLines[i].Country < finalLines[j].Country
		}
		if fraudVal(finalLines[i].Fraud) != fraudVal(finalLines[j].Fraud) {
			return fraudVal(finalLines[i].Fraud) < fraudVal(finalLines[j].Fraud)
		}
		return finalLines[i].MS < finalLines[j].MS
	})

	return finalLines
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asBool(v any) bool {
	b, _ := v.(bool)
	return b
}

func asInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		iv, _ := n.Int64()
		return int(iv)
	default:
		return 0
	}
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return 0
	}
}
