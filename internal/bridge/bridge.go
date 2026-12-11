package bridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"desklink/internal/config"
	"desklink/internal/portscan"
	"desklink/internal/syncer"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ServerNode struct {
	Port          int    `json:"port"`
	PID           int    `json:"pid"`
	ProcessName   string `json:"processName"`
	Shared        bool   `json:"shared"`
	Manual        bool   `json:"manual"`
	ActiveTunnels int64  `json:"activeTunnels"`
}

type ClientNode struct {
	Port               int    `json:"port"`
	ProcessName        string `json:"processName"`
	Listening          bool   `json:"listening"`
	DisconnectedByUser bool   `json:"disconnectedByUser"`
	ErrorText          string `json:"errorText"`
	ActiveTunnels      int64  `json:"activeTunnels"`
}

type WireState struct {
	ServerName      string          `json:"serverName"`
	DownloadsShared bool            `json:"downloadsShared"`
	SharedPorts     []portscan.Item `json:"sharedPorts"`
	Timestamp       int64           `json:"timestamp"`
}

type Snapshot struct {
	Role              string       `json:"role"`
	BridgePort        int          `json:"bridgePort"`
	ConnectedClients  int          `json:"connectedClients"`
	ControlConnected  bool         `json:"controlConnected"`
	RemoteServerName  string       `json:"remoteServerName"`
	DownloadsShared   bool         `json:"downloadsShared"`
	RemoteDownloadsOn bool         `json:"remoteDownloadsOn"`
	SyncedFilesCount  int          `json:"syncedFilesCount"`
	LastSyncedFile    string       `json:"lastSyncedFile"`
	SharedPorts       []ServerNode `json:"sharedPorts"`
	DetectedPorts     []ServerNode `json:"detectedPorts"`
	ClientPorts       []ClientNode `json:"clientPorts"`
}

type clientListener struct {
	port        int
	procName    string
	ln          net.Listener
	errText     string
	activeCount atomic.Int64
	connsMu     sync.Mutex
	conns       map[net.Conn]struct{}
}

type stagedEntry struct {
	localPath string
	createdAt time.Time
}

type Service struct {
	mu sync.Mutex

	role            string
	kvmPort         int
	bridgePort      int
	uiPort          int
	serverName      string
	remoteHost      string
	downloadsDir    string
	clipStageDir    string
	downloadsShared bool
	dlTracker       *syncer.DownloadsTracker
	onChange        func()
	onIncomingClip  func(paths []string)

	// Server state
	httpSrv      *http.Server
	bridgeLn     net.Listener
	loopCancel   context.CancelFunc
	scanned      map[int]portscan.Item
	manualPorts  map[int]string
	sharedSet    map[int]bool
	srvTunnels   map[int]*atomic.Int64
	srvConns     map[int]map[net.Conn]struct{}
	sseClients   map[chan []byte]struct{}
	stagedFiles  map[string]stagedEntry
	clipBatches  map[string][]string

	// Client state
	dlSyncCancel      context.CancelFunc
	controlConnected  bool
	remoteServerName  string
	remoteDownloadsOn bool
	remoteShared      map[int]portscan.Item
	userDisconnected  map[int]bool
	clientListeners   map[int]*clientListener
}

func NewService(downloadsDir string, onChange func()) *Service {
	clipDir := filepath.Join(os.TempDir(), "DeskLinkClipboard")
	_ = os.MkdirAll(clipDir, 0o755)
	cleanOldTempDirs(clipDir, 12*time.Hour)

	s := &Service{
		downloadsDir:     downloadsDir,
		clipStageDir:     clipDir,
		downloadsShared:  true,
		onChange:         onChange,
		scanned:          make(map[int]portscan.Item),
		manualPorts:      make(map[int]string),
		sharedSet:        make(map[int]bool),
		srvTunnels:       make(map[int]*atomic.Int64),
		srvConns:         make(map[int]map[net.Conn]struct{}),
		sseClients:       make(map[chan []byte]struct{}),
		stagedFiles:      make(map[string]stagedEntry),
		clipBatches:      make(map[string][]string),
		remoteShared:     make(map[int]portscan.Item),
		userDisconnected: make(map[int]bool),
		clientListeners:  make(map[int]*clientListener),
	}
	s.dlTracker = syncer.NewDownloadsTracker(downloadsDir, func() {
		s.notify()
	})
	return s
}

func (s *Service) SetIncomingClipboardFilesHandler(fn func(paths []string)) {
	s.mu.Lock()
	s.onIncomingClip = fn
	s.mu.Unlock()
}

func (s *Service) ClipboardStageDir() string {
	return s.clipStageDir
}

func cleanOldTempDirs(root string, maxAge time.Duration) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func randomHexToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// StageLocalFile registers a local file on Server so Client can pull it via /bridge/staged?token=...
func (s *Service) StageLocalFile(localPath string) (string, error) {
	st, err := os.Stat(localPath)
	if err != nil || st.IsDir() {
		return "", fmt.Errorf("invalid file")
	}
	tok := randomHexToken()
	now := time.Now()

	s.mu.Lock()
	for k, v := range s.stagedFiles {
		if now.Sub(v.createdAt) > 30*time.Minute {
			delete(s.stagedFiles, k)
		}
	}
	s.stagedFiles[tok] = stagedEntry{localPath: localPath, createdAt: now}
	s.mu.Unlock()
	return tok, nil
}

func (s *Service) notify() {
	if s.onChange != nil {
		s.onChange()
	}
}

func cleanHost(raw string) string {
	h := strings.TrimSpace(strings.Split(raw, ",")[0])
	if strings.HasPrefix(h, "http://") || strings.HasPrefix(h, "https://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	if host, _, err := net.SplitHostPort(h); err == nil && host != "" {
		return host
	}
	return h
}

func (s *Service) ApplyConfig(cfg config.Config, uiPort int) {
	targetHost := cleanHost(cfg.RemoteHost)
	wantDl := cfg.ShareEnabled && cfg.DownloadsSync

	s.mu.Lock()
	s.uiPort = uiPort
	sameServer := cfg.Role == "server" && s.role == "server" && s.bridgePort == cfg.BridgePort && s.bridgeLn != nil
	if sameServer {
		s.serverName = cfg.DeviceName
		wasDl := s.downloadsShared
		s.downloadsShared = wantDl
		var payload []byte
		if wasDl != wantDl {
			payload = s.encodeWireLocked()
		}
		s.mu.Unlock()
		if wantDl && !wasDl {
			go s.dlTracker.CaptureBaseline()
		}
		if payload != nil {
			s.broadcastSSE(payload)
		}
		s.RefreshPorts()
		s.notify()
		return
	}

	sameClient := cfg.Role == "client" && s.role == "client" && s.bridgePort == cfg.BridgePort && s.remoteHost == targetHost && s.loopCancel != nil
	if sameClient {
		s.serverName = cfg.DeviceName
		s.mu.Unlock()
		s.notify()
		return
	}
	s.mu.Unlock()

	s.Stop()

	s.mu.Lock()
	s.role = cfg.Role
	s.kvmPort = cfg.KVMPort
	s.bridgePort = cfg.BridgePort
	s.serverName = cfg.DeviceName
	s.remoteHost = targetHost
	s.downloadsShared = wantDl
	s.mu.Unlock()

	if cfg.Role == "server" {
		s.startServer(cfg.BridgePort)
	} else if cfg.Role == "client" && targetHost != "" {
		s.startClient(targetHost, cfg.BridgePort)
	}
	s.notify()
}

func (s *Service) Stop() {
	s.mu.Lock()
	if s.dlSyncCancel != nil {
		s.dlSyncCancel()
		s.dlSyncCancel = nil
	}
	if s.loopCancel != nil {
		s.loopCancel()
		s.loopCancel = nil
	}
	s.controlConnected = false
	s.remoteDownloadsOn = false
	s.remoteServerName = ""
	s.remoteShared = make(map[int]portscan.Item)

	for port, cl := range s.clientListeners {
		s.closeClientListenerLocked(port, cl)
	}
	s.clientListeners = make(map[int]*clientListener)

	for ch := range s.sseClients {
		close(ch)
		delete(s.sseClients, ch)
	}
	for port := range s.srvConns {
		s.closeServerPortConnsLocked(port)
	}

	ln := s.bridgeLn
	srv := s.httpSrv
	s.bridgeLn = nil
	s.httpSrv = nil
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		_ = srv.Shutdown(ctx)
		cancel()
	}
}

// ==================== SERVER MODE ====================

func (s *Service) startServer(port int) {
	if s.downloadsShared {
		go s.dlTracker.CaptureBaseline()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/bridge/state", s.handleBridgeState)
	mux.HandleFunc("/bridge/events", s.handleBridgeSSE)
	mux.HandleFunc("/bridge/tunnel", s.handleBridgeTunnel)
	mux.HandleFunc("/bridge/downloads/list", s.handleDownloadsList)
	mux.HandleFunc("/bridge/downloads/file", s.handleDownloadsFile)
	mux.HandleFunc("/bridge/downloads/upload", s.handleDownloadsUpload)
	mux.HandleFunc("/bridge/staged", s.handleStagedFile)
	mux.HandleFunc("/bridge/clipboard/upload", s.handleClipboardUpload)
	mux.HandleFunc("/bridge/clipboard/commit", s.handleClipboardCommit)

	srv := &http.Server{Handler: mux}
	ctx, cancel := context.WithCancel(context.Background())

	s.mu.Lock()
	s.httpSrv = srv
	s.loopCancel = cancel
	s.mu.Unlock()

	go func() {
		var ln net.Listener
		for {
			if ctx.Err() != nil {
				return
			}
			var err error
			ln, err = net.Listen("tcp", ":"+strconv.Itoa(port))
			if err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
		s.mu.Lock()
		if ctx.Err() != nil {
			s.mu.Unlock()
			_ = ln.Close()
			return
		}
		s.bridgeLn = ln
		s.mu.Unlock()
		s.notify()
		_ = srv.Serve(ln)
	}()

	s.RefreshPorts()

	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.RefreshPorts()
			}
		}
	}()
}

func (s *Service) RefreshPorts() {
	s.mu.Lock()
	if s.role != "server" {
		s.mu.Unlock()
		return
	}
	exclude := map[int]bool{
		s.kvmPort:    true,
		s.bridgePort: true,
		s.uiPort:     true,
		22:           true,
		5000:         true,
		7000:         true,
		33331:        true,
	}
	s.mu.Unlock()

	list := portscan.ScanListening(exclude)
	latest := make(map[int]portscan.Item, len(list))
	for _, it := range list {
		latest[it.Port] = it
	}

	s.mu.Lock()
	changed := len(latest) != len(s.scanned)
	if !changed {
		for k, v := range latest {
			if old, ok := s.scanned[k]; !ok || old.ProcessName != v.ProcessName {
				changed = true
				break
			}
		}
	}
	s.scanned = latest

	sharedChanged := false
	for port := range s.sharedSet {
		_, inScan := s.scanned[port]
		_, inManual := s.manualPorts[port]
		if !inScan && !inManual {
			delete(s.sharedSet, port)
			s.closeServerPortConnsLocked(port)
			sharedChanged = true
			changed = true
		}
	}

	var payload []byte
	if sharedChanged {
		payload = s.encodeWireLocked()
	}
	s.mu.Unlock()

	if sharedChanged {
		s.broadcastSSE(payload)
	}
	if changed {
		s.notify()
	}
}

func (s *Service) SetPortShared(port int, shared bool, manualLabel string) {
	if port <= 0 || port > 65535 {
		return
	}
	s.mu.Lock()
	if port == s.kvmPort || port == s.bridgePort {
		s.mu.Unlock()
		return
	}
	if shared {
		if _, ok := s.scanned[port]; !ok {
			if _, okM := s.manualPorts[port]; !okM {
				lbl := strings.TrimSpace(manualLabel)
				if lbl == "" {
					lbl = "custom"
				}
				s.manualPorts[port] = lbl
			}
		}
		s.sharedSet[port] = true
	} else {
		delete(s.sharedSet, port)
		if _, inScan := s.scanned[port]; !inScan {
			delete(s.manualPorts, port)
		}
		s.closeServerPortConnsLocked(port)
	}
	payload := s.encodeWireLocked()
	s.mu.Unlock()

	s.broadcastSSE(payload)
	s.notify()
}

func (s *Service) encodeWireLocked() []byte {
	ports := make([]portscan.Item, 0, len(s.sharedSet))
	for p := range s.sharedSet {
		if sp, ok := s.scanned[p]; ok {
			ports = append(ports, sp)
		} else {
			ports = append(ports, portscan.Item{
				Port:        p,
				ProcessName: s.manualPorts[p],
			})
		}
	}
	sort.Slice(ports, func(i, j int) bool { return ports[i].Port < ports[j].Port })

	ws := WireState{
		ServerName:      s.serverName,
		DownloadsShared: s.downloadsShared,
		SharedPorts:     ports,
		Timestamp:       time.Now().UnixMilli(),
	}
	raw, _ := json.Marshal(ws)
	return raw
}

func (s *Service) broadcastSSE(payload []byte) {
	s.mu.Lock()
	clients := make([]chan []byte, 0, len(s.sseClients))
	for ch := range s.sseClients {
		clients = append(clients, ch)
	}
	s.mu.Unlock()

	for _, ch := range clients {
		select {
		case ch <- payload:
		default:
		}
	}
}

func (s *Service) handleBridgeState(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	payload := s.encodeWireLocked()
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(payload)
}

func (s *Service) handleBridgeSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan []byte, 8)
	s.mu.Lock()
	s.sseClients[ch] = struct{}{}
	initMsg := s.encodeWireLocked()
	s.mu.Unlock()
	s.notify()

	defer func() {
		s.mu.Lock()
		if _, exists := s.sseClients[ch]; exists {
			delete(s.sseClients, ch)
			close(ch)
		}
		s.mu.Unlock()
		s.notify()
	}()

	_, _ = fmt.Fprintf(w, "data: %s\n\n", initMsg)
	flusher.Flush()

	ping := time.NewTicker(12 * time.Second)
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
}

func dialLocalPort(port int) (net.Conn, error) {
	c, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 1200*time.Millisecond)
	if err == nil {
		return c, nil
	}
	return net.DialTimeout("tcp6", fmt.Sprintf("[::1]:%d", port), 1200*time.Millisecond)
}

func (s *Service) handleBridgeTunnel(w http.ResponseWriter, r *http.Request) {
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port <= 0 || port > 65535 {
		http.Error(w, "invalid port", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	allowed := s.sharedSet[port]
	counter := s.srvTunnels[port]
	if counter == nil {
		counter = &atomic.Int64{}
		s.srvTunnels[port] = counter
	}
	s.mu.Unlock()

	if !allowed {
		http.Error(w, "port not shared", http.StatusForbidden)
		return
	}

	targetConn, err := dialLocalPort(port)
	if err != nil {
		http.Error(w, "target unreachable", http.StatusBadGateway)
		return
	}

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = targetConn.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}

	clientConn, clientBuf, err := hj.Hijack()
	if err != nil {
		_ = targetConn.Close()
		return
	}

	_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	s.mu.Lock()
	if s.srvConns[port] == nil {
		s.srvConns[port] = make(map[net.Conn]struct{})
	}
	s.srvConns[port][clientConn] = struct{}{}
	s.srvConns[port][targetConn] = struct{}{}
	s.mu.Unlock()

	counter.Add(1)
	s.notify()

	defer func() {
		_ = clientConn.Close()
		_ = targetConn.Close()
		s.mu.Lock()
		if m := s.srvConns[port]; m != nil {
			delete(m, clientConn)
			delete(m, targetConn)
		}
		s.mu.Unlock()
		counter.Add(-1)
		s.notify()
	}()

	if n := clientBuf.Reader.Buffered(); n > 0 {
		if peek, _ := clientBuf.Reader.Peek(n); len(peek) > 0 {
			_, _ = targetConn.Write(peek)
		}
	}

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(targetConn, clientConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(clientConn, targetConn)
		done <- struct{}{}
	}()
	<-done
}

func (s *Service) closeServerPortConnsLocked(port int) {
	if m, ok := s.srvConns[port]; ok {
		for c := range m {
			_ = c.Close()
		}
		delete(s.srvConns, port)
	}
}

// ==================== DOWNLOADS ENDPOINTS ====================

func (s *Service) isDownloadsAllowed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.downloadsShared
}

func (s *Service) handleDownloadsList(w http.ResponseWriter, _ *http.Request) {
	if !s.isDownloadsAllowed() {
		http.Error(w, "downloads sharing disabled", http.StatusForbidden)
		return
	}
	items, err := s.dlTracker.ListFiles()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(items)
}

func (s *Service) handleDownloadsFile(w http.ResponseWriter, r *http.Request) {
	if !s.isDownloadsAllowed() {
		http.Error(w, "downloads sharing disabled", http.StatusForbidden)
		return
	}
	name := filepath.Base(r.URL.Query().Get("name"))
	if name == "" || name == "." || name == ".." || syncer.IsTempFileName(name) {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	full := filepath.Join(s.downloadsDir, name)
	st, err := os.Stat(full)
	if err != nil || st.IsDir() {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	http.ServeFile(w, r, full)
}

func (s *Service) handleDownloadsUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.isDownloadsAllowed() {
		http.Error(w, "downloads sharing disabled", http.StatusForbidden)
		return
	}
	name := filepath.Base(r.URL.Query().Get("name"))
	mtimeMs, _ := strconv.ParseInt(r.URL.Query().Get("mtime"), 10, 64)
	saved, err := s.dlTracker.SaveIncoming(name, mtimeMs, r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "savedAs": saved})
}

func (s *Service) handleStagedFile(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.URL.Query().Get("token"))
	s.mu.Lock()
	entry, ok := s.stagedFiles[tok]
	s.mu.Unlock()
	if !ok || entry.localPath == "" {
		http.Error(w, "token expired or not found", http.StatusNotFound)
		return
	}
	st, err := os.Stat(entry.localPath)
	if err != nil || st.IsDir() {
		http.Error(w, "file unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(entry.localPath)))
	http.ServeFile(w, r, entry.localPath)
}

func (s *Service) handleClipboardUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	batch := filepath.Base(strings.TrimSpace(r.URL.Query().Get("batch")))
	name := filepath.Base(strings.TrimSpace(r.URL.Query().Get("name")))
	if batch == "" || batch == "." || batch == ".." || name == "" || name == "." || name == ".." {
		http.Error(w, "invalid batch or name", http.StatusBadRequest)
		return
	}
	batchDir := filepath.Join(s.clipStageDir, batch)
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	dest := filepath.Join(batchDir, name)
	fp, err := os.Create(dest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, copyErr := io.Copy(fp, r.Body)
	closeErr := fp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dest)
		http.Error(w, "write failed", http.StatusInternalServerError)
		return
	}

	s.mu.Lock()
	s.clipBatches[batch] = append(s.clipBatches[batch], dest)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Service) handleClipboardCommit(w http.ResponseWriter, r *http.Request) {
	batch := filepath.Base(strings.TrimSpace(r.URL.Query().Get("batch")))
	s.mu.Lock()
	paths := s.clipBatches[batch]
	delete(s.clipBatches, batch)
	cb := s.onIncomingClip
	s.mu.Unlock()

	if len(paths) > 0 && cb != nil {
		go cb(paths)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "count": len(paths)})
}

// PushClipboardFilesToServer uploads copied Client files to Server and commits them to Server's native clipboard.
func (s *Service) PushClipboardFilesToServer(localPaths []string) error {
	s.mu.Lock()
	host := s.remoteHost
	port := s.bridgePort
	s.mu.Unlock()
	if host == "" || len(localPaths) == 0 {
		return nil
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	batch := fmt.Sprintf("cb-%d-%s", time.Now().UnixMilli(), randomHexToken()[:8])
	client := &http.Client{Timeout: 120 * time.Second}
	uploaded := 0

	for _, p := range localPaths {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() > 500*1024*1024 {
			continue
		}
		fp, err := os.Open(p)
		if err != nil {
			continue
		}
		u := fmt.Sprintf("http://%s/bridge/clipboard/upload?batch=%s&name=%s", addr, url.QueryEscape(batch), url.QueryEscape(filepath.Base(p)))
		req, err := http.NewRequest(http.MethodPost, u, fp)
		if err != nil {
			_ = fp.Close()
			continue
		}
		resp, err := client.Do(req)
		_ = fp.Close()
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			uploaded++
		}
	}

	if uploaded > 0 {
		commitURL := fmt.Sprintf("http://%s/bridge/clipboard/commit?batch=%s", addr, url.QueryEscape(batch))
		if resp, err := client.Post(commitURL, "application/json", strings.NewReader("{}")); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	return nil
}

// PullStagedClipboardFiles downloads Server-staged clipboard files onto Client's temp folder for CF_HDROP paste.
func (s *Service) PullStagedClipboardFiles(items []struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}) ([]string, error) {
	s.mu.Lock()
	host := s.remoteHost
	port := s.bridgePort
	s.mu.Unlock()
	if host == "" || len(items) == 0 {
		return nil, nil
	}

	cleanOldTempDirs(s.clipStageDir, 12*time.Hour)
	batchDir := filepath.Join(s.clipStageDir, fmt.Sprintf("cb-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(batchDir, 0o755); err != nil {
		return nil, err
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	client := &http.Client{Timeout: 120 * time.Second}
	var saved []string

	for _, it := range items {
		name := filepath.Base(it.Name)
		if name == "" || name == "." || name == ".." || it.Token == "" {
			continue
		}
		u := fmt.Sprintf("http://%s/bridge/staged?token=%s", addr, url.QueryEscape(it.Token))
		resp, err := client.Get(u)
		if err != nil {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			continue
		}
		dest := filepath.Join(batchDir, name)
		fp, err := os.Create(dest)
		if err != nil {
			_ = resp.Body.Close()
			continue
		}
		_, copyErr := io.Copy(fp, resp.Body)
		closeErr := fp.Close()
		_ = resp.Body.Close()
		if copyErr == nil && closeErr == nil {
			saved = append(saved, dest)
		} else {
			_ = os.Remove(dest)
		}
	}
	return saved, nil
}

// ==================== CLIENT MODE ====================

func (s *Service) startClient(host string, port int) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.loopCancel = cancel
	s.mu.Unlock()

	go func() {
		client := &http.Client{Timeout: 0}
		for {
			if ctx.Err() != nil {
				return
			}
			s.consumeSSE(ctx, client, host, port)

			s.mu.Lock()
			if s.dlSyncCancel != nil {
				s.dlSyncCancel()
				s.dlSyncCancel = nil
			}
			if s.controlConnected || len(s.remoteShared) > 0 || s.remoteDownloadsOn {
				s.controlConnected = false
				s.remoteDownloadsOn = false
				s.remoteShared = make(map[int]portscan.Item)
				s.syncClientListenersLocked()
				s.mu.Unlock()
				s.notify()
			} else {
				s.mu.Unlock()
			}

			select {
			case <-ctx.Done():
				return
			case <-time.After(1800 * time.Millisecond):
			}
		}
	}()
}

func (s *Service) consumeSSE(ctx context.Context, client *http.Client, host string, port int) {
	u := fmt.Sprintf("http://%s/bridge/events", net.JoinHostPort(host, strconv.Itoa(port)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return
	}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}

	s.mu.Lock()
	s.controlConnected = true
	s.mu.Unlock()
	s.notify()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ws WireState
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ws); err != nil {
			continue
		}
		s.applyWireState(ws)
	}
}

func (s *Service) applyWireState(ws WireState) {
	nextRemote := make(map[int]portscan.Item, len(ws.SharedPorts))
	for _, sp := range ws.SharedPorts {
		if sp.Port > 0 && sp.Port <= 65535 {
			nextRemote[sp.Port] = sp
		}
	}

	s.mu.Lock()
	wasDlOn := s.remoteDownloadsOn
	s.remoteServerName = ws.ServerName
	s.remoteDownloadsOn = ws.DownloadsShared
	host := s.remoteHost
	port := s.bridgePort

	if ws.DownloadsShared && !wasDlOn && s.dlSyncCancel == nil && host != "" {
		dlCtx, dlCancel := context.WithCancel(context.Background())
		s.dlSyncCancel = dlCancel
		go s.runClientDownloadsSync(dlCtx, host, port)
	} else if !ws.DownloadsShared && s.dlSyncCancel != nil {
		s.dlSyncCancel()
		s.dlSyncCancel = nil
	}

	for p := range s.userDisconnected {
		if _, stillShared := nextRemote[p]; !stillShared {
			delete(s.userDisconnected, p)
		}
	}
	s.remoteShared = nextRemote
	s.syncClientListenersLocked()
	s.mu.Unlock()

	s.notify()
}

func (s *Service) SetClientPortDisconnected(port int, disconnected bool) {
	s.mu.Lock()
	if disconnected {
		s.userDisconnected[port] = true
	} else {
		delete(s.userDisconnected, port)
	}
	s.syncClientListenersLocked()
	s.mu.Unlock()
	s.notify()
}

func (s *Service) syncClientListenersLocked() {
	for port, cl := range s.clientListeners {
		_, stillShared := s.remoteShared[port]
		if !stillShared || s.userDisconnected[port] {
			s.closeClientListenerLocked(port, cl)
			delete(s.clientListeners, port)
		} else {
			cl.procName = s.remoteShared[port].ProcessName
		}
	}

	for port, sp := range s.remoteShared {
		if s.userDisconnected[port] {
			continue
		}
		existing, ok := s.clientListeners[port]
		if !ok || existing.ln == nil {
			cl := &clientListener{
				port:     port,
				procName: sp.ProcessName,
				conns:    make(map[net.Conn]struct{}),
			}
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				cl.errText = err.Error()
				s.clientListeners[port] = cl
				continue
			}
			cl.ln = ln
			s.clientListeners[port] = cl
			go s.acceptClientLoop(cl, s.remoteHost, s.bridgePort)
		}
	}
}

func (s *Service) closeClientListenerLocked(_ int, cl *clientListener) {
	if cl.ln != nil {
		_ = cl.ln.Close()
		cl.ln = nil
	}
	cl.connsMu.Lock()
	for c := range cl.conns {
		_ = c.Close()
	}
	cl.conns = make(map[net.Conn]struct{})
	cl.connsMu.Unlock()
}

func (s *Service) acceptClientLoop(cl *clientListener, host string, port int) {
	for {
		localConn, err := cl.ln.Accept()
		if err != nil {
			return
		}
		go s.bridgeClientConn(cl, localConn, host, port)
	}
}

func (s *Service) bridgeClientConn(cl *clientListener, localConn net.Conn, host string, port int) {
	remoteAddr := net.JoinHostPort(host, strconv.Itoa(port))
	remoteConn, err := net.DialTimeout("tcp", remoteAddr, 3*time.Second)
	if err != nil {
		_ = localConn.Close()
		return
	}

	req := fmt.Sprintf("GET /bridge/tunnel?port=%d HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\n\r\n", cl.port, remoteAddr)
	if _, err := remoteConn.Write([]byte(req)); err != nil {
		_ = remoteConn.Close()
		_ = localConn.Close()
		return
	}

	br := bufio.NewReader(remoteConn)
	status, err := br.ReadString('\n')
	if err != nil || !strings.Contains(status, "200") {
		_ = remoteConn.Close()
		_ = localConn.Close()
		return
	}
	for {
		hdr, err := br.ReadString('\n')
		if err != nil {
			_ = remoteConn.Close()
			_ = localConn.Close()
			return
		}
		if hdr == "\r\n" || hdr == "\n" {
			break
		}
	}

	cl.connsMu.Lock()
	cl.conns[localConn] = struct{}{}
	cl.conns[remoteConn] = struct{}{}
	cl.connsMu.Unlock()

	cl.activeCount.Add(1)
	s.notify()

	defer func() {
		_ = localConn.Close()
		_ = remoteConn.Close()
		cl.connsMu.Lock()
		delete(cl.conns, localConn)
		delete(cl.conns, remoteConn)
		cl.connsMu.Unlock()
		cl.activeCount.Add(-1)
		s.notify()
	}()

	if n := br.Buffered(); n > 0 {
		if peek, _ := br.Peek(n); len(peek) > 0 {
			_, _ = localConn.Write(peek)
		}
	}

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(remoteConn, localConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(localConn, remoteConn)
		done <- struct{}{}
	}()
	<-done
}

func (s *Service) fetchRemoteDownloads(host string, port int) ([]syncer.FileInfo, error) {
	c := &http.Client{Timeout: 4 * time.Second}
	u := fmt.Sprintf("http://%s/bridge/downloads/list", net.JoinHostPort(host, strconv.Itoa(port)))
	resp, err := c.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out []syncer.FileInfo
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) runClientDownloadsSync(ctx context.Context, host string, port int) {
	s.dlTracker.CaptureBaseline()

	type rec struct {
		size    int64
		modTime int64
	}
	serverBaseline := make(map[string]rec)
	if initList, err := s.fetchRemoteDownloads(host, port); err == nil {
		for _, it := range initList {
			serverBaseline[it.Name] = rec{size: it.Size, modTime: it.ModTime}
		}
	}

	httpClient := &http.Client{Timeout: 0}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			active := s.controlConnected && s.remoteDownloadsOn
			s.mu.Unlock()
			if !active {
				continue
			}

			// 1) Client -> Server: push new local downloads straight to Host Downloads
			for _, item := range s.dlTracker.PendingLocalUploads() {
				if ctx.Err() != nil {
					return
				}
				fp, err := os.Open(filepath.Join(s.downloadsDir, item.Name))
				if err != nil {
					continue
				}
				u := fmt.Sprintf("http://%s/bridge/downloads/upload?name=%s&mtime=%d", addr, url.QueryEscape(item.Name), item.ModTime)
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, fp)
				if err != nil {
					_ = fp.Close()
					continue
				}
				resp, err := httpClient.Do(req)
				_ = fp.Close()
				if err != nil {
					continue
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					s.dlTracker.MarkSynced(item.Name, item.Size, item.ModTime)
					serverBaseline[item.Name] = rec{size: item.Size, modTime: item.ModTime}
				}
			}

			// 2) Server -> Client: pull new Host Downloads files onto Client Downloads
			remoteList, err := s.fetchRemoteDownloads(host, port)
			if err != nil {
				continue
			}
			nowMs := time.Now().UnixMilli()
			for _, rItem := range remoteList {
				if ctx.Err() != nil {
					return
				}
				if nowMs-rItem.ModTime < 600 {
					continue
				}
				if b, ok := serverBaseline[rItem.Name]; ok && b.size == rItem.Size && b.modTime == rItem.ModTime {
					continue
				}
				localPath := filepath.Join(s.downloadsDir, rItem.Name)
				if st, err := os.Stat(localPath); err == nil && !st.IsDir() && st.Size() == rItem.Size {
					serverBaseline[rItem.Name] = rec{size: rItem.Size, modTime: rItem.ModTime}
					s.dlTracker.MarkSynced(rItem.Name, rItem.Size, st.ModTime().UnixMilli())
					continue
				}

				u := fmt.Sprintf("http://%s/bridge/downloads/file?name=%s", addr, url.QueryEscape(rItem.Name))
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
				if err != nil {
					continue
				}
				resp, err := httpClient.Do(req)
				if err != nil {
					continue
				}
				if resp.StatusCode == http.StatusOK {
					if _, err := s.dlTracker.SaveIncoming(rItem.Name, rItem.ModTime, resp.Body); err == nil {
						serverBaseline[rItem.Name] = rec{size: rItem.Size, modTime: rItem.ModTime}
					}
				}
				_ = resp.Body.Close()
			}
		}
	}
}

func (s *Service) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	syncedCount, lastFile := s.dlTracker.Stats()
	snap := Snapshot{
		Role:              s.role,
		BridgePort:        s.bridgePort,
		ConnectedClients:  len(s.sseClients),
		ControlConnected:  s.controlConnected,
		RemoteServerName:  s.remoteServerName,
		DownloadsShared:   s.downloadsShared,
		RemoteDownloadsOn: s.remoteDownloadsOn,
		SyncedFilesCount:  syncedCount,
		LastSyncedFile:    lastFile,
		SharedPorts:       []ServerNode{},
		DetectedPorts:     []ServerNode{},
		ClientPorts:       []ClientNode{},
	}

	if s.role == "server" {
		all := make(map[int]bool)
		for p := range s.scanned {
			all[p] = true
		}
		for p := range s.manualPorts {
			all[p] = true
		}
		sorted := make([]int, 0, len(all))
		for p := range all {
			sorted = append(sorted, p)
		}
		sort.Ints(sorted)

		for _, p := range sorted {
			sp, inScan := s.scanned[p]
			name := sp.ProcessName
			if !inScan {
				name = s.manualPorts[p]
			}
			var active int64
			if c := s.srvTunnels[p]; c != nil {
				active = c.Load()
			}
			node := ServerNode{
				Port:          p,
				PID:           sp.PID,
				ProcessName:   name,
				Shared:        s.sharedSet[p],
				Manual:        !inScan,
				ActiveTunnels: active,
			}
			if node.Shared {
				snap.SharedPorts = append(snap.SharedPorts, node)
			} else {
				snap.DetectedPorts = append(snap.DetectedPorts, node)
			}
		}
	} else if s.role == "client" {
		sorted := make([]int, 0, len(s.remoteShared))
		for p := range s.remoteShared {
			sorted = append(sorted, p)
		}
		sort.Ints(sorted)

		for _, p := range sorted {
			sp := s.remoteShared[p]
			cn := ClientNode{
				Port:               p,
				ProcessName:        sp.ProcessName,
				DisconnectedByUser: s.userDisconnected[p],
			}
			if cl, ok := s.clientListeners[p]; ok {
				cn.Listening = cl.ln != nil
				cn.ErrorText = cl.errText
				cn.ActiveTunnels = cl.activeCount.Load()
			}
			snap.ClientPorts = append(snap.ClientPorts, cn)
		}
		sort.SliceStable(snap.ClientPorts, func(i, j int) bool {
			if snap.ClientPorts[i].DisconnectedByUser != snap.ClientPorts[j].DisconnectedByUser {
				return !snap.ClientPorts[i].DisconnectedByUser
			}
			return snap.ClientPorts[i].Port < snap.ClientPorts[j].Port
		})
	}

	return snap
}
