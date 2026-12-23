package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var version = "1.0.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]

	var err error
	switch sub {
	case "init":
		err = cmdInit(args)
	case "probe":
		err = cmdProbe(args)
	case "serve":
		err = cmdServe(args)
	case "version", "-v", "--version":
		fmt.Printf("v2bx-ur %s\n", version)
		return
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", sub)
		printUsage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`v2bx-ur - URnetwork residential exit gateway for V2bX

Usage:
  v2bx-ur init   [--dir /etc/V2bX/ur] [--api-key urn_xxx | --auth-code XXXXX] [--force]
  v2bx-ur probe  [--dir /etc/V2bX/ur] [--countries US,HK,SG,JP,KR,GB,DE,FR,NL,CA,TR]
                 [--per-country 20] [--max-res 4] [--max-dc 3] [--batch 25] [--timeout 14s]
  v2bx-ur serve  [--dir /etc/V2bX/ur] [--socks 127.0.0.1:10808] [--api 127.0.0.1:10809]
  v2bx-ur version
`)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	dirFlag := fs.String("dir", "", "URnetwork data directory (default /etc/V2bX/ur or $V2BX_UR_DIR)")
	apiKey := fs.String("api-key", os.Getenv("UR_API_KEY"), "URnetwork API key (urn_xxx)")
	authCode := fs.String("auth-code", os.Getenv("UR_AUTH_CODE"), "URnetwork one-time auth code")
	desc := fs.String("description", "v2bx-ur-gateway", "client description")
	force := fs.Bool("force", false, "regenerate client.jwt even if it exists")
	_ = fs.Parse(args)

	paths := getPaths(resolveURDir(*dirFlag))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	return initClient(ctx, paths, *apiKey, *authCode, *desc, *force)
}

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	dirFlag := fs.String("dir", "", "URnetwork data directory (default /etc/V2bX/ur or $V2BX_UR_DIR)")
	countriesStr := fs.String("countries", "US,HK,SG,JP,KR,GB,DE,FR,NL,CA,TR", "comma-separated ISO-2 country codes")
	perCountry := fs.Int("per-country", 20, "max candidate providers per country")
	maxRes := fs.Int("max-res", 4, "max residential exits kept per country")
	maxDC := fs.Int("max-dc", 3, "max non-residential exits kept per country")
	batchSize := fs.Int("batch", 25, "concurrent providers per probe batch")
	timeout := fs.Duration("timeout", 14*time.Second, "per-provider probe timeout")
	skipProbe := fs.Bool("skip-probe", false, "re-classify existing probe-results.json without probing")
	apiKey := fs.String("api-key", os.Getenv("UR_API_KEY"), "URnetwork API key (fallback: api_key.txt)")
	verbose := fs.Bool("verbose", false, "verbose connect logs")
	_ = fs.Parse(args)

	paths := getPaths(resolveURDir(*dirFlag))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rc, err := ensureRuntime(paths)
	if err != nil {
		return err
	}

	var results []ProbeResult
	if *skipProbe {
		raw, err := os.ReadFile(paths.ProbeRaw)
		if err != nil {
			return fmt.Errorf("read %s: %w", paths.ProbeRaw, err)
		}
		if err := json.Unmarshal(raw, &results); err != nil {
			return fmt.Errorf("parse %s: %w", paths.ProbeRaw, err)
		}
	} else {
		token := strings.TrimSpace(*apiKey)
		if token == "" {
			if b, err := os.ReadFile(paths.APIKey); err == nil {
				token = strings.TrimSpace(string(b))
			}
		}
		if token == "" {
			return errors.New("missing UR_API_KEY / api_key.txt; run `v2bx-ur init` first")
		}
		countries := strings.Split(*countriesStr, ",")
		cands, err := enumerateCountries(ctx, token, countries, 3, *perCountry)
		if err != nil {
			return err
		}
		if len(cands) == 0 {
			return errors.New("enumeration returned 0 candidates")
		}
		fmt.Printf("[enum] total candidates=%d\n", len(cands))

		gw, err := startURGateway(ctx, paths, *verbose)
		if err != nil {
			return err
		}
		results = gw.RunProbe(cands, *batchSize, *timeout)
		gw.Close()

		if err := writeJSONAtomic(paths.ProbeRaw, results, 0o600); err != nil {
			return fmt.Errorf("save probe results: %w", err)
		}
	}

	okIPs := make([]string, 0, len(results))
	seenIP := make(map[string]struct{})
	for _, r := range results {
		if r.OK && r.IP != "" {
			if _, dup := seenIP[r.IP]; !dup {
				seenIP[r.IP] = struct{}{}
				okIPs = append(okIPs, r.IP)
			}
		}
	}
	if len(okIPs) == 0 {
		return errors.New("no live exits found during probe")
	}

	fmt.Printf("[classify] cross-checking %d unique exit IPs with ip-api.com ...\n", len(okIPs))
	ipapiMap := batchIPAPI(ctx, okIPs)
	lines := classifyAndSelect(results, ipapiMap, *maxRes, *maxDC)

	lf := &LinesFile{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		Lines:     lines,
	}
	if err := writeJSONAtomic(paths.Lines, lf, 0o600); err != nil {
		return fmt.Errorf("save %s: %w", paths.Lines, err)
	}

	resN, ispN, dcN := 0, 0, 0
	for _, l := range lines {
		switch l.Kind {
		case kindResidential:
			resN++
		case kindISP:
			ispN++
		default:
			dcN++
		}
	}
	fmt.Printf("[done] wrote %d lines (res=%d isp=%d dc=%d) -> %s\n", len(lines), resN, ispN, dcN, paths.Lines)
	for _, l := range lines {
		fmt.Printf("  [%-3s] %-6s %-42s (%s %dms)\n", l.Kind, l.ID, l.Name, l.IP, l.MS)
	}

	// Best-effort hot reload if v2bx-ur serve is already running locally.
	if rc.APIAddr != "" {
		notifyReload(rc.APIAddr)
	}
	return nil
}

func notifyReload(apiAddr string) {
	hc := &http.Client{Timeout: 3 * time.Second}
	resp, err := hc.Post("http://"+apiAddr+"/reload", "application/json", nil)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		fmt.Printf("[reload] notified running v2bx-ur gateway at %s\n", apiAddr)
	}
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dirFlag := fs.String("dir", "", "URnetwork data directory (default /etc/V2bX/ur or $V2BX_UR_DIR)")
	socksFlag := fs.String("socks", "", "override SOCKS5 listen address")
	apiFlag := fs.String("api", "", "override local management HTTP API address")
	verbose := fs.Bool("verbose", false, "verbose connect logs")
	_ = fs.Parse(args)

	paths := getPaths(resolveURDir(*dirFlag))
	rc, err := ensureRuntime(paths)
	if err != nil {
		return err
	}
	if *socksFlag != "" {
		rc.SocksAddr = *socksFlag
	}
	if *apiFlag != "" {
		rc.APIAddr = *apiFlag
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	gw, err := startURGateway(ctx, paths, *verbose)
	if err != nil {
		return err
	}
	defer gw.Close()

	loaded, err := gw.ReloadLines(paths.Lines)
	if err != nil {
		return fmt.Errorf("load lines: %w", err)
	}
	fmt.Printf("loaded %d exit lines from %s\n", loaded, paths.Lines)

	startReloadSignalWatcher(ctx, func() {
		n, rerr := gw.ReloadLines(paths.Lines)
		if rerr != nil {
			fmt.Fprintf(os.Stderr, "reload lines error: %v\n", rerr)
			return
		}
		fmt.Printf("reloaded %d exit lines via signal\n", n)
	})

	// Local HTTP management API (loopback only).
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		total, res, isp, dc, _ := gw.Stats()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"lines":      total,
			"res":        res,
			"isp":        isp,
			"dc":         dc,
			"socks_addr": rc.SocksAddr,
		})
	})
	mux.HandleFunc("/lines", func(w http.ResponseWriter, r *http.Request) {
		_, _, _, _, lines := gw.Stats()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(LinesFile{Lines: lines})
	})
	mux.HandleFunc("/reload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		n, rerr := gw.ReloadLines(paths.Lines)
		if rerr != nil {
			http.Error(w, rerr.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "lines": n})
	})

	apiSrv := &http.Server{
		Addr:              rc.APIAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = apiSrv.Shutdown(sctx)
	}()
	go func() {
		fmt.Printf("management API listening on http://%s\n", rc.APIAddr)
		if err := apiSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "api server error: %v\n", err)
		}
	}()

	ln, err := net.Listen("tcp", rc.SocksAddr)
	if err != nil {
		return fmt.Errorf("listen socks5 %s: %w", rc.SocksAddr, err)
	}
	fmt.Printf("SOCKS5 proxy listening on %s\n", rc.SocksAddr)

	socksSrv := &SocksServer{
		Password: rc.SocksPass,
		Dial:     gw.DialTarget,
		Timeout:  20 * time.Second,
	}
	return socksSrv.Serve(ctx, ln)
}
