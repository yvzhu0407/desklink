package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

type Side string

const (
	SideTop    Side = "top"
	SideBottom Side = "bottom"
	SideLeft   Side = "left"
	SideRight  Side = "right"
)

type ScreenLayout struct {
	TargetID int     `json:"targetId"` // Host display ID to dock against (0 = auto outermost)
	Side     Side    `json:"side"`     // "top" | "bottom" | "left" | "right"
	Slide    float64 `json:"slide"`    // -1.0 .. +1.0 continuous edge/corner offset (0 = centered)
}

type Config struct {
	Role          string       `json:"role"`          // "server" | "client"
	DeviceName    string       `json:"deviceName"`    // local hostname
	RemoteHost    string       `json:"remoteHost"`    // server IP when role == "client"
	PeerName      string       `json:"peerName"`      // last known peer name
	PeerWidth     int          `json:"peerWidth"`     // cached peer virtual screen width
	PeerHeight    int          `json:"peerHeight"`    // cached peer virtual screen height
	KVMPort       int          `json:"kvmPort"`       // default 24800
	BridgePort    int          `json:"bridgePort"`    // default 24801
	ShareEnabled  bool         `json:"shareEnabled"`  // default true (KVM + Downloads combined)
	DownloadsSync      bool         `json:"downloadsSync"`      // default true (follows ShareEnabled)
	MacKeymap          bool         `json:"macKeymap"`          // map Mac Cmd/Opt/Ctrl -> Win Ctrl/Alt/Win
	HandoffEnabled     bool         `json:"handoffEnabled"`     // drag window to edge or hotkey to handoff to client
	HandoffCloseSource bool         `json:"handoffCloseSource"` // close source Mac tab/doc after handoff to free RAM
	Layout             ScreenLayout `json:"layout"`
}

type Store struct {
	mu           sync.RWMutex
	path         string
	downloadsDir string
	cfg          Config
}

func appConfigDir() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appData, "DeskLink")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "DeskLink")
	default:
		return filepath.Join(home, ".config", "DeskLink")
	}
}

func NewStore() *Store {
	dir := appConfigDir()
	_ = os.MkdirAll(dir, 0o755)

	home, _ := os.UserHomeDir()
	dlDir := filepath.Join(home, "Downloads")
	_ = os.MkdirAll(dlDir, 0o755)

	s := &Store{
		path:         filepath.Join(dir, "config.json"),
		downloadsDir: dlDir,
		cfg:          defaultConfig(),
	}
	s.loadOrSeed()
	return s
}

func defaultConfig() Config {
	host, _ := os.Hostname()
	if host == "" {
		host = "DeskLink"
	}
	role := "server"
	if runtime.GOOS == "windows" {
		role = "client"
	}
	return Config{
		Role:          role,
		DeviceName:    host,
		PeerWidth:     1920,
		PeerHeight:    1080,
		KVMPort:       24800,
		BridgePort:    24801,
		ShareEnabled:       true,
		DownloadsSync:      true,
		MacKeymap:          true,
		HandoffEnabled:     true,
		HandoffCloseSource: true,
		Layout: ScreenLayout{
			TargetID: 0,
			Side:     SideTop,
			Slide:    0,
		},
	}
}

func normalize(c *Config) {
	if c.Role != "server" && c.Role != "client" {
		if runtime.GOOS == "windows" {
			c.Role = "client"
		} else {
			c.Role = "server"
		}
	}
	c.DeviceName = strings.TrimSpace(c.DeviceName)
	if c.DeviceName == "" {
		if h, _ := os.Hostname(); h != "" {
			c.DeviceName = h
		} else {
			c.DeviceName = "DeskLink"
		}
	}
	c.RemoteHost = strings.TrimSpace(c.RemoteHost)
	c.PeerName = strings.TrimSpace(c.PeerName)
	if c.PeerWidth < 320 {
		c.PeerWidth = 1920
	}
	if c.PeerHeight < 240 {
		c.PeerHeight = 1080
	}
	if c.KVMPort <= 0 || c.KVMPort >= 65534 {
		c.KVMPort = 24800
	}
	if c.BridgePort <= 0 || c.BridgePort >= 65535 || c.BridgePort == c.KVMPort {
		c.BridgePort = c.KVMPort + 1
	}
	switch c.Layout.Side {
	case SideTop, SideBottom, SideLeft, SideRight:
	default:
		c.Layout.Side = SideTop
	}
	if c.Layout.Slide < -1.0 {
		c.Layout.Slide = -1.0
	} else if c.Layout.Slide > 1.0 {
		c.Layout.Slide = 1.0
	}
}

func (s *Store) loadOrSeed() {
	if raw, err := os.ReadFile(s.path); err == nil {
		loaded := defaultConfig()
		if json.Unmarshal(raw, &loaded) == nil {
			normalize(&loaded)
			s.cfg = loaded
			return
		}
	}
	s.seedFromLegacyDeskflow()
	normalize(&s.cfg)
	_ = s.saveLocked()
}

func (s *Store) seedFromLegacyDeskflow() {
	home, _ := os.UserHomeDir()
	var legacyConf, legacySrv string
	if runtime.GOOS == "windows" {
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		legacyConf = filepath.Join(appData, "Deskflow", "Deskflow.conf")
		legacySrv = filepath.Join(appData, "Deskflow", "deskflow-server.conf")
	} else if runtime.GOOS == "darwin" {
		legacyConf = filepath.Join(home, "Library", "Deskflow", "Deskflow.conf")
		legacySrv = filepath.Join(home, "Library", "Deskflow", "deskflow-server.conf")
	}
	if legacyConf == "" {
		return
	}
	data, err := os.ReadFile(legacyConf)
	if err != nil {
		return
	}
	sec := ""
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec = strings.ToLower(line[1 : len(line)-1])
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v := strings.TrimSpace(line[eq+1:])
		switch sec {
		case "core":
			switch k {
			case "computerName":
				if v != "" {
					s.cfg.DeviceName = v
				}
			case "coreMode":
				if v == "1" || strings.EqualFold(v, "client") {
					s.cfg.Role = "client"
				} else if v == "2" || strings.EqualFold(v, "server") {
					s.cfg.Role = "server"
				}
			case "port":
				if p, err := strconv.Atoi(v); err == nil && p > 0 && p < 65534 {
					s.cfg.KVMPort = p
					s.cfg.BridgePort = p + 1
				}
			}
		case "client":
			if k == "remoteHost" && v != "" {
				parts := strings.Split(v, ",")
				s.cfg.RemoteHost = strings.TrimSpace(parts[0])
			}
		}
	}

	if srvRaw, err := os.ReadFile(legacySrv); err == nil {
		for _, rawLine := range strings.Split(string(srvRaw), "\n") {
			line := strings.TrimSpace(rawLine)
			if strings.HasSuffix(line, ":") {
				name := strings.TrimSuffix(line, ":")
				if name != "" && !strings.EqualFold(name, s.cfg.DeviceName) && !strings.HasPrefix(name, "section") {
					s.cfg.PeerName = name
				}
			}
			for _, dir := range []struct {
				key  string
				side Side
			}{
				{"up", SideTop},
				{"down", SideBottom},
				{"left", SideLeft},
				{"right", SideRight},
			} {
				if strings.HasPrefix(line, dir.key) && strings.Contains(line, "=") {
					parts := strings.SplitN(line, "=", 2)
					target := strings.TrimSpace(parts[1])
					if idx := strings.IndexByte(target, '('); idx > 0 {
						target = strings.TrimSpace(target[:idx])
					}
					if target != "" && !strings.EqualFold(target, s.cfg.DeviceName) {
						s.cfg.Layout.Side = dir.side
						s.cfg.PeerName = target
					}
				}
			}
		}
	}
}

func (s *Store) DownloadsDir() string {
	return s.downloadsDir
}

func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Store) Update(fn func(*Config)) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	fn(&next)
	normalize(&next)
	s.cfg = next
	err := s.saveLocked()
	return s.cfg, err
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
