package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultURDir     = "/etc/V2bX/ur"
	defaultSocksAddr = "127.0.0.1:10808"
	defaultAPIAddr   = "127.0.0.1:10809"

	defaultAPIURL     = "https://api.bringyour.com"
	defaultConnectURL = "wss://connect.bringyour.com"

	kindResidential = "res"
	kindISP         = "isp"
	kindDatacenter  = "dc"

	autoResID       = "auto-res"
	autoResCCPrefix = "auto-res-"
)

type RuntimeConfig struct {
	SocksAddr string `json:"socks_addr"`
	SocksPass string `json:"socks_pass"`
	APIAddr   string `json:"api_addr"`
}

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

type LinesFile struct {
	UpdatedAt string `json:"updated_at,omitempty"`
	Lines     []Line `json:"lines"`
}

type StateFile struct {
	InstanceID string `json:"instance_id"`
}

type ProbeCandidate struct {
	ID         string `json:"id"`
	ProviderID string `json:"provider_id"`
	Country    string `json:"country"`
}

type ProbeResult struct {
	ProviderID string         `json:"provider_id"`
	Country    string         `json:"country"`
	OK         bool           `json:"ok"`
	IP         string         `json:"ip,omitempty"`
	MS         int64          `json:"ms"`
	IPPure     map[string]any `json:"ippure,omitempty"`
	Err        string         `json:"err,omitempty"`
}

type urPaths struct {
	Dir        string
	Runtime    string
	Lines      string
	APIKey     string
	JWT        string
	ClientJSON string
	State      string
	ProbeRaw   string
}

func resolveURDir(flagDir string) string {
	if s := strings.TrimSpace(flagDir); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("V2BX_UR_DIR")); s != "" {
		return s
	}
	return defaultURDir
}

func getPaths(dir string) urPaths {
	return urPaths{
		Dir:        dir,
		Runtime:    filepath.Join(dir, "runtime.json"),
		Lines:      filepath.Join(dir, "lines.json"),
		APIKey:     filepath.Join(dir, "api_key.txt"),
		JWT:        filepath.Join(dir, "client.jwt"),
		ClientJSON: filepath.Join(dir, "client.json"),
		State:      filepath.Join(dir, "state.json"),
		ProbeRaw:   filepath.Join(dir, "probe-results.json"),
	}
}

func ensureRuntime(paths urPaths) (*RuntimeConfig, error) {
	rc := &RuntimeConfig{
		SocksAddr: defaultSocksAddr,
		APIAddr:   defaultAPIAddr,
	}
	data, err := os.ReadFile(paths.Runtime)
	if err == nil {
		if jerr := json.Unmarshal(data, rc); jerr != nil {
			return nil, fmt.Errorf("parse %s: %w", paths.Runtime, jerr)
		}
		if strings.TrimSpace(rc.SocksAddr) == "" {
			rc.SocksAddr = defaultSocksAddr
		}
		if strings.TrimSpace(rc.APIAddr) == "" {
			rc.APIAddr = defaultAPIAddr
		}
		if rc.SocksPass != "" {
			return rc, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate socks password: %w", err)
	}
	rc.SocksPass = hex.EncodeToString(buf)
	if err := writeJSONAtomic(paths.Runtime, rc, 0o600); err != nil {
		return nil, err
	}
	return rc, nil
}

func loadLinesFile(path string) (*LinesFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &LinesFile{Lines: []Line{}}, nil
		}
		return nil, err
	}
	var lf LinesFile
	if err := json.Unmarshal(data, &lf); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if lf.Lines == nil {
		lf.Lines = []Line{}
	}
	return &lf, nil
}

func writeSecretFile(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeBytesAtomic(path, []byte(content), 0o600)
}

func writeJSONAtomic(path string, v any, perm os.FileMode) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeBytesAtomic(path, data, perm)
}

func writeBytesAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmpName, path); err2 != nil {
			_ = os.Remove(tmpName)
			return err2
		}
	}
	return nil
}
