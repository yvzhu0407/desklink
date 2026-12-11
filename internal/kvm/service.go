package kvm

import (
	"bufio"
	"context"
	"crypto/sha256"
	"desklink/internal/config"
	"desklink/internal/handoff"
	"desklink/internal/layout"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type BridgeConnector interface {
	ClipboardStageDir() string
	StageLocalFile(localPath string) (string, error)
	SetPortShared(port int, shared bool, label string)
	PushClipboardFilesToServer(localPaths []string) error
	PullStagedClipboardFiles(items []struct {
		Token string `json:"token"`
		Name  string `json:"name"`
	}) ([]string, error)
}

type StatusSnapshot struct {
	Running              bool             `json:"running"`
	Connected            bool             `json:"connected"`
	RemoteActive         bool             `json:"remoteActive"`
	AccessibilityTrusted bool             `json:"accessibilityTrusted"`
	CaptureActive        bool             `json:"captureActive"`
	PeerName             string           `json:"peerName"`
	PeerPlatform         string           `json:"peerPlatform"`
	HostDisplays         []layout.Display `json:"hostDisplays"`
	HostScreenW          int              `json:"hostScreenW"`
	HostScreenH          int              `json:"hostScreenH"`
	PeerScreenW          int              `json:"peerScreenW"`
	PeerScreenH          int              `json:"peerScreenH"`
	LatencyMs            int64            `json:"latencyMs"`
	LastHandoff          string           `json:"lastHandoff"`
	LocalIPs             []string         `json:"localIPs"`
}

type Service struct {
	mu       sync.Mutex
	store    *config.Store
	bridge   BridgeConnector
	onChange func()

	role               string
	kvmPort            int
	bridgePort         int
	deviceName         string
	remoteHost         string
	shareEnabled       bool
	macKeymap          bool
	handoffEnabled     bool
	handoffCloseSource bool
	screenLayout       config.ScreenLayout

	loopCancel context.CancelFunc
	serverLn   net.Listener

	activeConn   net.Conn
	activeWriter *FrameWriter
	sendQueue    chan func(*FrameWriter)

	connected    bool
	peerName     string
	peerPlatform string
	peerW        int
	peerH        int
	latencyMs    int64

	inRemote      bool
	remoteX       float64
	remoteY       float64
	enteredAt     time.Time
	leftAt        time.Time
	lastHandoffAt time.Time
	lastHandoff   string

	clipMu       sync.Mutex
	lastClipHash [32]byte
}

func NewService(store *config.Store, br BridgeConnector, onChange func()) *Service {
	cfg := store.Get()
	s := &Service{
		store:              store,
		bridge:             br,
		onChange:           onChange,
		peerName:           cfg.PeerName,
		peerW:              cfg.PeerWidth,
		peerH:              cfg.PeerHeight,
		bridgePort:         cfg.BridgePort,
		macKeymap:          cfg.MacKeymap,
		handoffEnabled:     cfg.HandoffEnabled,
		handoffCloseSource: cfg.HandoffCloseSource,
		screenLayout:       cfg.Layout,
	}
	platformSetCaptureCallbacks(captureHandlers{
		onLocalMouse:    s.handleLocalMouse,
		onRemoteDelta:   s.handleRemoteDelta,
		onRemoteButton:  s.handleRemoteButton,
		onRemoteWheel:   s.handleRemoteWheel,
		onRemoteKey:     s.handleRemoteKey,
		onEscape:        s.forceExitRemoteCenter,
		onHotkeyHandoff: func() { _ = s.TriggerHandoff(0) },
	})
	return s
}

func (s *Service) notify() {
	if s.onChange != nil {
		s.onChange()
	}
}

func (s *Service) CheckAccessibility(prompt bool) bool {
	ok := platformCheckPermission(prompt)
	if ok && s.isServerRunning() {
		platformStartCapture()
	}
	s.notify()
	return ok
}

func (s *Service) isServerRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shareEnabled && s.role == "server" && s.loopCancel != nil
}

// ApplyConfig hot-updates layout & keymap in 0ms without dropping active connections,
// and only restarts listeners when role, port, target host, or shareEnabled changes.
func (s *Service) ApplyConfig(cfg config.Config) {
	s.mu.Lock()
	s.deviceName = cfg.DeviceName
	s.bridgePort = cfg.BridgePort
	s.macKeymap = cfg.MacKeymap
	s.handoffEnabled = cfg.HandoffEnabled
	s.handoffCloseSource = cfg.HandoffCloseSource
	s.screenLayout = cfg.Layout
	if cfg.PeerName != "" && s.peerName == "" {
		s.peerName = cfg.PeerName
	}
	if s.peerW <= 0 {
		s.peerW = cfg.PeerWidth
	}
	if s.peerH <= 0 {
		s.peerH = cfg.PeerHeight
	}

	needRestart := s.role != cfg.Role ||
		s.kvmPort != cfg.KVMPort ||
		s.remoteHost != cfg.RemoteHost ||
		s.shareEnabled != cfg.ShareEnabled
	s.mu.Unlock()

	if !needRestart {
		s.notify()
		return
	}

	s.Stop()

	s.mu.Lock()
	s.role = cfg.Role
	s.kvmPort = cfg.KVMPort
	s.remoteHost = cfg.RemoteHost
	s.shareEnabled = cfg.ShareEnabled
	s.mu.Unlock()

	if !cfg.ShareEnabled {
		s.notify()
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.loopCancel = cancel
	s.mu.Unlock()

	if cfg.Role == "server" {
		s.startServer(ctx, cfg.KVMPort)
	} else if cfg.Role == "client" && cfg.RemoteHost != "" {
		s.startClient(ctx, cfg.RemoteHost, cfg.KVMPort)
	}
	s.notify()
}

func (s *Service) Stop() {
	s.forceExitRemoteCenter()
	platformStopCapture()
	platformReleaseAllInjected()
	platformSetClientCursorVisible(true)

	s.mu.Lock()
	cancel := s.loopCancel
	s.loopCancel = nil
	ln := s.serverLn
	s.serverLn = nil
	conn := s.activeConn
	s.activeConn = nil
	s.activeWriter = nil
	s.connected = false
	s.latencyMs = 0
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	if conn != nil {
		_ = conn.Close()
	}
}

func (s *Service) Snapshot() StatusSnapshot {
	hb := platformVirtualBounds()
	displays := platformGetDisplays()
	trusted := platformCheckPermission(false)
	capOn := platformIsCaptureActive()

	s.mu.Lock()
	running := s.shareEnabled && s.loopCancel != nil
	snap := StatusSnapshot{
		Running:              running,
		Connected:            s.connected,
		RemoteActive:         s.inRemote,
		AccessibilityTrusted: trusted,
		CaptureActive:        capOn,
		PeerName:             s.peerName,
		PeerPlatform:         s.peerPlatform,
		HostDisplays:         displays,
		HostScreenW:          int(hb.W),
		HostScreenH:          int(hb.H),
		PeerScreenW:          s.peerW,
		PeerScreenH:          s.peerH,
		LatencyMs:            s.latencyMs,
		LastHandoff:          s.lastHandoff,
		LocalIPs:             localIPv4List(),
	}
	s.mu.Unlock()

	if snap.PeerScreenW <= 0 {
		snap.PeerScreenW = 1920
	}
	if snap.PeerScreenH <= 0 {
		snap.PeerScreenH = 1080
	}
	return snap
}

// ==================== SERVER & CLIENT LOOPS ====================

func configureTCPSocket(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(10 * time.Second)
	}
}

func (s *Service) startServer(ctx context.Context, port int) {
	initiallyTrusted := platformCheckPermission(false)
	if initiallyTrusted {
		platformStartCapture()
	}

	// Auto-attach event tap (and refresh WindowServer connection if newly authorized) once Accessibility is granted
	go func() {
		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !platformIsCaptureActive() && platformCheckPermission(false) {
					if !initiallyTrusted && runtime.GOOS == "darwin" {
						if exe, err := os.Executable(); err == nil {
							appBundle := filepath.Dir(filepath.Dir(filepath.Dir(exe)))
							if strings.HasSuffix(appBundle, ".app") {
								_ = exec.Command("/usr/bin/open", "-n", appBundle).Start()
								time.Sleep(150 * time.Millisecond)
								os.Exit(0)
							}
						}
					}
					if platformStartCapture() {
						s.notify()
					}
				}
			}
		}
	}()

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
		s.serverLn = ln
		s.mu.Unlock()

		for {
			conn, err := ln.Accept()
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				time.Sleep(200 * time.Millisecond)
				continue
			}
			configureTCPSocket(conn)
			go s.handleSession(ctx, conn, true)
		}
	}()
}

func (s *Service) startClient(ctx context.Context, host string, port int) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	go func() {
		for {
			if ctx.Err() != nil {
				return
			}
			dialer := net.Dialer{Timeout: 2500 * time.Millisecond}
			conn, err := dialer.DialContext(ctx, "tcp", addr)
			if err == nil {
				configureTCPSocket(conn)
				s.handleSession(ctx, conn, false)
				platformReleaseAllInjected()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}()
}

func (s *Service) enqueue(fn func(*FrameWriter)) {
	s.mu.Lock()
	q := s.sendQueue
	s.mu.Unlock()
	if q == nil {
		return
	}
	select {
	case q <- fn:
	default:
		// Drop oldest frame only under extreme network stall so HID tap never blocks
	}
}

func (s *Service) handleSession(ctx context.Context, conn net.Conn, isServer bool) {
	hb := platformVirtualBounds()
	s.mu.Lock()
	myHs := Handshake{
		Magic:    ProtocolMagic,
		Hostname: s.deviceName,
		Platform: runtime.GOOS,
		ScreenW:  int(hb.W),
		ScreenH:  int(hb.H),
	}
	s.mu.Unlock()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var peerHs Handshake
	var err error
	if isServer {
		peerHs, err = ReadHandshake(conn)
		if err == nil {
			err = WriteHandshake(conn, myHs)
		}
	} else {
		err = WriteHandshake(conn, myHs)
		if err == nil {
			peerHs, err = ReadHandshake(conn)
		}
	}
	if err != nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})

	// Replace any previous stale connection cleanly
	s.mu.Lock()
	oldConn := s.activeConn
	if oldConn != nil && oldConn != conn {
		_ = oldConn.Close()
	}
	fw := NewFrameWriter(conn)
	q := make(chan func(*FrameWriter), 512)
	s.activeConn = conn
	s.activeWriter = fw
	s.sendQueue = q
	s.connected = true
	if peerHs.Hostname != "" {
		s.peerName = peerHs.Hostname
	}
	s.peerPlatform = peerHs.Platform
	if peerHs.ScreenW > 200 && peerHs.ScreenH > 200 {
		s.peerW = peerHs.ScreenW
		s.peerH = peerHs.ScreenH
	}
	s.mu.Unlock()

	// Persist learned peer display dimensions & hostname for instant accurate UI rendering
	if isServer && (peerHs.Hostname != "" || peerHs.ScreenW > 200) {
		_, _ = s.store.Update(func(c *config.Config) {
			if peerHs.Hostname != "" {
				c.PeerName = peerHs.Hostname
			}
			if peerHs.ScreenW > 200 && peerHs.ScreenH > 200 {
				c.PeerWidth = peerHs.ScreenW
				c.PeerHeight = peerHs.ScreenH
			}
		})
	}
	s.notify()

	// When acting as Client, hide idle Windows cursor while Host owns active control
	if !isServer {
		platformSetClientCursorVisible(false)
	}

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer func() {
		sessCancel()
		_ = conn.Close()
		if isServer {
			s.forceExitRemoteCenter()
		} else {
			platformReleaseAllInjected()
			platformSetClientCursorVisible(true)
		}
		s.mu.Lock()
		if s.activeConn == conn {
			s.activeConn = nil
			s.activeWriter = nil
			s.sendQueue = nil
			s.connected = false
			s.latencyMs = 0
		}
		s.mu.Unlock()
		s.notify()
	}()

	// Dedicated non-blocking writer goroutine
	go func() {
		for {
			select {
			case <-sessCtx.Done():
				return
			case job := <-q:
				_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
				job(fw)
			}
		}
	}()

	// Heartbeat RTT + screen resolution watcher + clipboard watcher
	go s.sessionAuxLoop(sessCtx, isServer)

	// Reader loop
	br := bufio.NewReaderSize(conn, 32*1024)
	for {
		op, err := br.ReadByte()
		if err != nil {
			return
		}
		switch op {
		case OpEnter:
			var payload [8]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			x := int32(binary.BigEndian.Uint32(payload[0:4]))
			y := int32(binary.BigEndian.Uint32(payload[4:8]))
			s.mu.Lock()
			s.inRemote = true
			s.mu.Unlock()
			platformSetClientCursorVisible(true)
			platformInjectMouseAbs(x, y)
			s.notify()

		case OpLeave:
			s.mu.Lock()
			s.inRemote = false
			s.mu.Unlock()
			platformReleaseAllInjected()
			platformSetClientCursorVisible(false)
			s.notify()

		case OpMouseAbs:
			var payload [8]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			x := int32(binary.BigEndian.Uint32(payload[0:4]))
			y := int32(binary.BigEndian.Uint32(payload[4:8]))
			platformInjectMouseAbs(x, y)

		case OpMouseButton:
			var payload [2]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			platformInjectMouseButton(payload[0], payload[1] != 0)

		case OpMouseWheel:
			var payload [4]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			dy := int16(binary.BigEndian.Uint16(payload[0:2]))
			dx := int16(binary.BigEndian.Uint16(payload[2:4]))
			platformInjectMouseWheel(dy, dx)

		case OpKey:
			var payload [3]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			vk := binary.BigEndian.Uint16(payload[0:2])
			flags := payload[2]
			platformInjectKey(vk, (flags&KeyFlagDown) != 0, (flags&KeyFlagExtended) != 0)

		case OpClipboard:
			var lenBuf [4]byte
			if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(lenBuf[:])
			if n == 0 || n > 4*1024*1024 {
				return
			}
			data := make([]byte, n)
			if _, err := io.ReadFull(br, data); err != nil {
				return
			}
			text := string(data)
			sum := sha256.Sum256(data)
			s.clipMu.Lock()
			s.lastClipHash = sum
			s.clipMu.Unlock()
			platformSetClipboard(text)

		case OpPing:
			var payload [8]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			nano := int64(binary.BigEndian.Uint64(payload[:]))
			s.enqueue(func(w *FrameWriter) { _ = w.SendPong(nano) })

		case OpPong:
			var payload [8]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			sent := int64(binary.BigEndian.Uint64(payload[:]))
			rtt := (time.Now().UnixNano() - sent) / int64(time.Millisecond)
			if rtt < 0 {
				rtt = 0
			}
			s.mu.Lock()
			changed := s.latencyMs != rtt
			s.latencyMs = rtt
			s.mu.Unlock()
			if changed {
				s.notify()
			}

		case OpScreenInfo:
			var payload [8]byte
			if _, err := io.ReadFull(br, payload[:]); err != nil {
				return
			}
			w := int(int32(binary.BigEndian.Uint32(payload[0:4])))
			h := int(int32(binary.BigEndian.Uint32(payload[4:8])))
			if w > 200 && h > 200 {
				s.mu.Lock()
				changed := s.peerW != w || s.peerH != h
				s.peerW = w
				s.peerH = h
				s.mu.Unlock()
				if changed {
					s.notify()
				}
			}

		case OpClipboardFiles:
			var lenBuf [4]byte
			if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(lenBuf[:])
			if n == 0 || n > 1024*1024 {
				return
			}
			raw := make([]byte, n)
			if _, err := io.ReadFull(br, raw); err != nil {
				return
			}
			var refs []ClipFileRef
			if json.Unmarshal(raw, &refs) == nil && len(refs) > 0 && s.bridge != nil {
				go s.receiveRemoteClipboardFiles(refs)
			}

		case OpHandoff:
			var lenBuf [4]byte
			if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(lenBuf[:])
			if n == 0 || n > 1024*1024 {
				return
			}
			raw := make([]byte, n)
			if _, err := io.ReadFull(br, raw); err != nil {
				return
			}
			var p handoff.Payload
			if json.Unmarshal(raw, &p) == nil {
				s.mu.Lock()
				rHost := s.remoteHost
				bPort := s.bridgePort
				s.lastHandoff = describeHandoff(p)
				s.mu.Unlock()
				s.notify()
				go func() {
					_ = handoff.ExecuteOnClient(p, rHost, bPort, s.store.DownloadsDir())
				}()
			}
		}
	}
}

func (s *Service) sessionAuxLoop(ctx context.Context, isServer bool) {
	clipTick := time.NewTicker(450 * time.Millisecond)
	pingTick := time.NewTicker(3 * time.Second)
	defer clipTick.Stop()
	defer pingTick.Stop()

	lastSeq := platformClipboardSeq()
	stageDir := ""
	if s.bridge != nil {
		stageDir = s.bridge.ClipboardStageDir()
	}
	if initFiles := platformGetClipboardFiles(stageDir); len(initFiles) > 0 {
		s.clipMu.Lock()
		s.lastClipHash = computeFilesClipHash(initFiles)
		s.clipMu.Unlock()
	} else if initTxt := platformGetClipboard(); initTxt != "" {
		s.clipMu.Lock()
		s.lastClipHash = sha256.Sum256([]byte(initTxt))
		s.clipMu.Unlock()
	}

	lastBounds := platformVirtualBounds()

	// Send initial ping immediately so RTT populates fast
	s.enqueue(func(w *FrameWriter) { _ = w.SendPing(time.Now().UnixNano()) })

	for {
		select {
		case <-ctx.Done():
			return

		case <-clipTick.C:
			seq := platformClipboardSeq()
			if seq != lastSeq {
				lastSeq = seq
				// Check file/screenshot clipboard BEFORE plain text (Finder puts both file URL and filename string!)
				if files := platformGetClipboardFiles(stageDir); len(files) > 0 {
					sum := computeFilesClipHash(files)
					s.clipMu.Lock()
					same := (sum == s.lastClipHash)
					if !same {
						s.lastClipHash = sum
					}
					s.clipMu.Unlock()
					if !same && s.bridge != nil {
						if isServer {
							var refs []ClipFileRef
							for _, fp := range files {
								st, err := os.Stat(fp)
								if err != nil || st.IsDir() || st.Size() > 500*1024*1024 {
									continue
								}
								if tok, err := s.bridge.StageLocalFile(fp); err == nil {
									refs = append(refs, ClipFileRef{
										Token: tok,
										Name:  filepath.Base(fp),
										Size:  st.Size(),
									})
								}
							}
							if len(refs) > 0 {
								s.enqueue(func(w *FrameWriter) { _ = w.SendClipboardFiles(refs) })
							}
						} else {
							filesCopy := append([]string(nil), files...)
							go func() {
								_ = s.bridge.PushClipboardFilesToServer(filesCopy)
							}()
						}
					}
					continue
				}

				txt := platformGetClipboard()
				if txt != "" && len(txt) <= 4*1024*1024 {
					sum := sha256.Sum256([]byte(txt))
					s.clipMu.Lock()
					same := (sum == s.lastClipHash)
					if !same {
						s.lastClipHash = sum
					}
					s.clipMu.Unlock()
					if !same {
						s.enqueue(func(w *FrameWriter) { _ = w.SendClipboard(txt) })
					}
				}
			}

		case <-pingTick.C:
			s.enqueue(func(w *FrameWriter) { _ = w.SendPing(time.Now().UnixNano()) })
			if !isServer {
				b := platformVirtualBounds()
				if int(b.W) != int(lastBounds.W) || int(b.H) != int(lastBounds.H) {
					lastBounds = b
					w32, h32 := int32(b.W), int32(b.H)
					s.enqueue(func(w *FrameWriter) { _ = w.SendScreenInfo(w32, h32) })
				}
			}
		}
	}
}

// ==================== SERVER HID CAPTURE HANDLERS ====================

func (s *Service) handleLocalMouse(hx, hy, dx, dy float64, isDrag bool) {
	s.mu.Lock()
	if !s.connected || s.inRemote || !s.shareEnabled || time.Since(s.leftAt) < 90*time.Millisecond {
		s.mu.Unlock()
		return
	}
	pw, ph := float64(s.peerW), float64(s.peerH)
	lay := s.screenLayout
	handoffOn := s.handoffEnabled
	s.mu.Unlock()

	displays := platformGetDisplays()
	peerRect := layout.ComputePeerRect(displays, pw, ph, lay)
	px, py, crossed := layout.TryCrossHostToPeer(displays, peerRect, hx, hy, dx, dy)
	if !crossed {
		return
	}

	// If user dragged a Mac window/tab across the seam, handoff that window/tab to Windows!
	if isDrag && handoffOn {
		if draggedPID := platformConsumeDraggedWindowPID(hx, hy); draggedPID > 0 {
			go func(pid int) {
				_ = s.TriggerHandoff(pid)
			}(draggedPID)
		}
	}

	s.mu.Lock()
	if !s.connected || s.inRemote {
		s.mu.Unlock()
		return
	}
	s.inRemote = true
	s.remoteX = px
	s.remoteY = py
	s.enteredAt = time.Now()
	s.mu.Unlock()

	platformEnterRemote()
	ix, iy := int32(px), int32(py)
	s.enqueue(func(w *FrameWriter) { _ = w.SendEnter(ix, iy) })
	s.notify()
}

func (s *Service) handleRemoteDelta(dx, dy float64) {
	displays := platformGetDisplays()

	s.mu.Lock()
	if !s.inRemote || !s.connected {
		s.mu.Unlock()
		return
	}
	pw, ph := float64(s.peerW), float64(s.peerH)
	lay := s.screenLayout
	justEntered := time.Since(s.enteredAt) < 90*time.Millisecond
	peerRect := layout.ComputePeerRect(displays, pw, ph, lay)

	nx, ny, returned := layout.AdvanceOrCrossPeerToHost(displays, peerRect, s.remoteX, s.remoteY, dx, dy)
	if returned && justEntered {
		// Prevent residual warp or trackpad jitter right at entry from immediately bouncing back to Host
		returned = false
		nx = math.Max(0, math.Min(peerRect.W-1, s.remoteX+dx))
		ny = math.Max(0, math.Min(peerRect.H-1, s.remoteY+dy))
	}
	if returned {
		s.inRemote = false
		s.leftAt = time.Now()
		s.mu.Unlock()

		platformLeaveRemote(nx, ny)
		s.enqueue(func(w *FrameWriter) { _ = w.SendLeave() })
		s.notify()
		return
	}

	s.remoteX = nx
	s.remoteY = ny
	ix, iy := int32(nx), int32(ny)
	s.mu.Unlock()

	s.enqueue(func(w *FrameWriter) { _ = w.SendMouseAbs(ix, iy) })
}

func (s *Service) handleRemoteButton(btn uint8, down bool) {
	s.mu.Lock()
	ok := s.inRemote && s.connected
	s.mu.Unlock()
	if !ok {
		return
	}
	s.enqueue(func(w *FrameWriter) { _ = w.SendMouseButton(btn, down) })
}

func (s *Service) handleRemoteWheel(dy, dx int16) {
	s.mu.Lock()
	ok := s.inRemote && s.connected
	s.mu.Unlock()
	if !ok {
		return
	}
	s.enqueue(func(w *FrameWriter) { _ = w.SendMouseWheel(dy, dx) })
}

func (s *Service) handleRemoteKey(macKeyCode uint16, down bool) {
	s.mu.Lock()
	ok := s.inRemote && s.connected
	habit := s.macKeymap
	s.mu.Unlock()
	if !ok {
		return
	}
	mapped, found := MapMacKeyToWin(macKeyCode, habit)
	if !found {
		return
	}
	s.enqueue(func(w *FrameWriter) { _ = w.SendKey(mapped.VK, down, mapped.Extended) })
}

func (s *Service) forceExitRemoteCenter() {
	s.mu.Lock()
	wasRemote := s.inRemote
	s.inRemote = false
	s.mu.Unlock()

	if wasRemote {
		hb := platformVirtualBounds()
		platformLeaveRemote(hb.X+hb.W/2, hb.Y+hb.H/2)
		s.enqueue(func(w *FrameWriter) { _ = w.SendLeave() })
		s.notify()
	}
}

func computeFilesClipHash(paths []string) [32]byte {
	items := make([]string, 0, len(paths))
	for _, p := range paths {
		var sz int64
		if st, err := os.Stat(p); err == nil {
			sz = st.Size()
		}
		items = append(items, fmt.Sprintf("%s:%d", filepath.Base(p), sz))
	}
	sort.Strings(items)
	return sha256.Sum256([]byte("FILES|" + strings.Join(items, "|")))
}

func (s *Service) receiveRemoteClipboardFiles(refs []ClipFileRef) {
	if s.bridge == nil || len(refs) == 0 {
		return
	}
	reqItems := make([]struct {
		Token string `json:"token"`
		Name  string `json:"name"`
	}, 0, len(refs))
	for _, r := range refs {
		reqItems = append(reqItems, struct {
			Token string `json:"token"`
			Name  string `json:"name"`
		}{Token: r.Token, Name: r.Name})
	}
	saved, err := s.bridge.PullStagedClipboardFiles(reqItems)
	if err != nil || len(saved) == 0 {
		return
	}
	sum := computeFilesClipHash(saved)
	s.clipMu.Lock()
	s.lastClipHash = sum
	s.clipMu.Unlock()
	platformSetClipboardFiles(saved)
}

// AcceptIncomingClipboardFiles is invoked when Client uploads Ctrl+C files to Server.
func (s *Service) AcceptIncomingClipboardFiles(paths []string) {
	if len(paths) == 0 {
		return
	}
	sum := computeFilesClipHash(paths)
	s.clipMu.Lock()
	s.lastClipHash = sum
	s.clipMu.Unlock()
	platformSetClipboardFiles(paths)
}

func describeHandoff(p handoff.Payload) string {
	switch p.Kind {
	case handoff.KindURL:
		return "已投放网页 · " + p.AppName
	case handoff.KindFile:
		return "已投放文档 · " + p.FileName
	case handoff.KindApp:
		return "已投放应用 · " + p.AppName
	}
	return ""
}

// TriggerHandoff captures the target Mac window (or frontmost app when targetPID == 0)
// and launches the corresponding webpage, document, or desktop app on the connected Client.
func (s *Service) TriggerHandoff(targetPID int) error {
	s.mu.Lock()
	if !s.connected || s.role != "server" {
		s.mu.Unlock()
		return fmt.Errorf("客户端未连接")
	}
	if time.Since(s.lastHandoffAt) < 450*time.Millisecond {
		s.mu.Unlock()
		return nil
	}
	s.lastHandoffAt = time.Now()
	closeSrc := s.handoffCloseSource
	s.mu.Unlock()

	payload, err := handoff.CaptureActiveWindow(targetPID, closeSrc)
	if err != nil {
		return err
	}

	switch payload.Kind {
	case handoff.KindURL:
		if rewritten, port, isLocal := handoff.ExtractLocalhostPort(payload.URL); isLocal && port > 0 {
			payload.URL = rewritten
			if s.bridge != nil {
				// Auto-share the localhost dev port so Client browser loads immediately without connection error
				s.bridge.SetPortShared(port, true, "auto")
				time.Sleep(80 * time.Millisecond)
			}
		}

	case handoff.KindFile:
		if payload.LocalPath == "" || s.bridge == nil {
			return fmt.Errorf("无法读取本地文件")
		}
		tok, err := s.bridge.StageLocalFile(payload.LocalPath)
		if err != nil {
			return err
		}
		payload.FileToken = tok
	}

	s.mu.Lock()
	s.lastHandoff = describeHandoff(payload)
	s.mu.Unlock()

	s.enqueue(func(w *FrameWriter) { _ = w.SendHandoff(payload) })
	s.notify()
	return nil
}

func localIPv4List() []string {
	var ips []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return ips
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() {
				continue
			}
			if v4 := ip.To4(); v4 != nil && !v4.IsLinkLocalUnicast() {
				ips = append(ips, v4.String())
			}
		}
	}
	return ips
}
