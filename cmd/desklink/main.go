package main

import (
	"desklink/internal/bridge"
	"desklink/internal/config"
	"desklink/internal/kvm"
	"desklink/internal/syswin"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

//go:embed static
var embeddedStatic embed.FS

type UIState struct {
	Config config.Config      `json:"config"`
	KVM    kvm.StatusSnapshot `json:"kvm"`
	Bridge bridge.Snapshot    `json:"bridge"`
}

type App struct {
	store    *config.Store
	kvmSvc   *kvm.Service
	brSvc    *bridge.Service
	uiPort   int
	sseMu    sync.Mutex
	watchers map[chan []byte]struct{}
}

func NewApp() *App {
	a := &App{
		store:    config.NewStore(),
		watchers: make(map[chan []byte]struct{}),
	}
	a.brSvc = bridge.NewService(a.store.DownloadsDir(), func() {
		a.broadcastUI()
	})
	a.kvmSvc = kvm.NewService(a.store, a.brSvc, func() {
		a.broadcastUI()
	})
	a.brSvc.SetIncomingClipboardFilesHandler(func(paths []string) {
		a.kvmSvc.AcceptIncomingClipboardFiles(paths)
	})
	return a
}

func (a *App) snapshot() UIState {
	return UIState{
		Config: a.store.Get(),
		KVM:    a.kvmSvc.Snapshot(),
		Bridge: a.brSvc.Snapshot(),
	}
}

func (a *App) broadcastUI() {
	raw, err := json.Marshal(a.snapshot())
	if err != nil {
		return
	}
	a.sseMu.Lock()
	list := make([]chan []byte, 0, len(a.watchers))
	for ch := range a.watchers {
		list = append(list, ch)
	}
	a.sseMu.Unlock()

	for _, ch := range list {
		select {
		case ch <- raw:
		default:
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]any{"ok": false, "error": err.Error()})
}

func (a *App) applyAll(cfg config.Config) {
	a.kvmSvc.ApplyConfig(cfg)
	a.brSvc.ApplyConfig(cfg, a.uiPort)
	a.broadcastUI()
}

func (a *App) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")

		ch := make(chan []byte, 8)
		a.sseMu.Lock()
		a.watchers[ch] = struct{}{}
		a.sseMu.Unlock()

		defer func() {
			a.sseMu.Lock()
			if _, ok := a.watchers[ch]; ok {
				delete(a.watchers, ch)
				close(ch)
			}
			a.sseMu.Unlock()
		}()

		initBytes, _ := json.Marshal(a.snapshot())
		_, _ = fmt.Fprintf(w, "data: %s\n\n", initBytes)
		flusher.Flush()

		ping := time.NewTicker(15 * time.Second)
		defer ping.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg, open := <-ch:
				if !open {
					return
				}
				_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
				flusher.Flush()
			case <-ping.C:
				_, _ = fmt.Fprint(w, ": ping\n\n")
				flusher.Flush()
			}
		}
	})

	mux.HandleFunc("/api/share/toggle", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		cfg, err := a.store.Update(func(c *config.Config) {
			c.ShareEnabled = req.Enabled
			c.DownloadsSync = req.Enabled
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		a.applyAll(cfg)
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/layout/update", func(w http.ResponseWriter, r *http.Request) {
		var req config.ScreenLayout
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		cfg, err := a.store.Update(func(c *config.Config) {
			c.Layout = req
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		// Hot-reloads KVM screen edge geometry in 0ms without dropping TCP connections
		a.kvmSvc.ApplyConfig(cfg)
		a.broadcastUI()
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/config/save", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Role               string `json:"role"`
			DeviceName         string `json:"deviceName"`
			RemoteHost         string `json:"remoteHost"`
			PeerName           string `json:"peerName"`
			MacKeymap          bool   `json:"macKeymap"`
			HandoffEnabled     bool   `json:"handoffEnabled"`
			HandoffCloseSource bool   `json:"handoffCloseSource"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		cfg, err := a.store.Update(func(c *config.Config) {
			if req.Role == "server" || req.Role == "client" {
				c.Role = req.Role
			}
			if req.DeviceName != "" {
				c.DeviceName = req.DeviceName
			}
			c.RemoteHost = req.RemoteHost
			if req.PeerName != "" {
				c.PeerName = req.PeerName
			}
			c.MacKeymap = req.MacKeymap
			c.HandoffEnabled = req.HandoffEnabled
			c.HandoffCloseSource = req.HandoffCloseSource
		})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		a.applyAll(cfg)
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/handoff/trigger", func(w http.ResponseWriter, _ *http.Request) {
		if err := a.kvmSvc.TriggerHandoff(0); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/kvm/trust", func(w http.ResponseWriter, _ *http.Request) {
		a.kvmSvc.CheckAccessibility(true)
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/ports/share", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Port   int    `json:"port"`
			Shared bool   `json:"shared"`
			Label  string `json:"label"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		a.brSvc.SetPortShared(req.Port, req.Shared, req.Label)
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/ports/refresh", func(w http.ResponseWriter, _ *http.Request) {
		a.brSvc.RefreshPorts()
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/client/disconnect", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Port         int  `json:"port"`
			Disconnected bool `json:"disconnected"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		a.brSvc.SetClientPortDisconnected(req.Port, req.Disconnected)
		writeJSON(w, http.StatusOK, a.snapshot())
	})

	mux.HandleFunc("/api/open-url", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if err := syswin.OpenURL(req.URL); err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/reveal-downloads", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if name != "" {
			full := filepath.Join(a.store.DownloadsDir(), filepath.Base(name))
			if _, err := os.Stat(full); err == nil {
				_ = syswin.RevealPath(full, true)
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
		}
		_ = syswin.RevealPath(a.store.DownloadsDir(), false)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		go func() {
			time.Sleep(100 * time.Millisecond)
			if !syswin.RequestQuit() {
				a.kvmSvc.Stop()
				a.brSvc.Stop()
				os.Exit(0)
			}
		}()
	})

	subFS, err := fs.Sub(embeddedStatic, "static")
	if err == nil {
		mux.Handle("/", http.FileServer(http.FS(subFS)))
	}
}

func main() {
	headless := flag.Bool("headless", false, "run DeskLink background daemon without opening UI window")
	uiPortFlag := flag.Int("ui-port", 0, "local HTTP UI port (0 = auto)")
	flag.Parse()

	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(*uiPortFlag))
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to bind local UI port: %v\n", err)
		os.Exit(1)
	}

	app := NewApp()
	app.uiPort = ln.Addr().(*net.TCPAddr).Port

	mux := http.NewServeMux()
	app.registerRoutes(mux)

	httpSrv := &http.Server{Handler: mux}
	go func() {
		_ = httpSrv.Serve(ln)
	}()

	cfg := app.store.Get()
	app.applyAll(cfg)

	// Prompt once on macOS server launch if Accessibility is not yet trusted
	if cfg.Role == "server" && !app.kvmSvc.CheckAccessibility(false) && !*headless {
		go func() {
			time.Sleep(500 * time.Millisecond)
			app.kvmSvc.CheckAccessibility(true)
		}()
	}

	uiURL := fmt.Sprintf("http://127.0.0.1:%d", app.uiPort)
	if *headless {
		fmt.Printf("DeskLink headless server listening at %s\n", uiURL)
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		app.kvmSvc.Stop()
		app.brSvc.Stop()
		return
	}

	_ = syswin.RunWindow("DeskLink", uiURL, 780, 550, func() {
		app.kvmSvc.Stop()
		app.brSvc.Stop()
	})
}
