package kvm

import (
	"bufio"
	"desklink/internal/handoff"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

const ProtocolMagic = "DESKLINK_KVM_V1"

const (
	OpEnter       uint8 = 1
	OpLeave       uint8 = 2
	OpMouseAbs    uint8 = 3
	OpMouseButton uint8 = 4
	OpMouseWheel  uint8 = 5
	OpKey         uint8 = 6
	OpClipboard   uint8 = 7
	OpPing        uint8 = 8
	OpPong           uint8 = 9
	OpScreenInfo     uint8 = 10
	OpClipboardFiles uint8 = 11
	OpHandoff        uint8 = 12
)

type ClipFileRef struct {
	Token string `json:"token"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
}

const (
	MouseBtnLeft    uint8 = 1
	MouseBtnRight   uint8 = 2
	MouseBtnMiddle  uint8 = 3
	MouseBtnBack    uint8 = 4
	MouseBtnForward uint8 = 5
)

const (
	KeyFlagDown     uint8 = 1 << 0
	KeyFlagExtended uint8 = 1 << 1
)

type Handshake struct {
	Magic    string `json:"magic"`
	Hostname string `json:"hostname"`
	Platform string `json:"platform"`
	ScreenW  int    `json:"screenW"`
	ScreenH  int    `json:"screenH"`
}

type FrameWriter struct {
	mu sync.Mutex
	bw *bufio.Writer
}

func NewFrameWriter(w io.Writer) *FrameWriter {
	return &FrameWriter{
		bw: bufio.NewWriterSize(w, 16*1024),
	}
}

func WriteHandshake(w io.Writer, hs Handshake) error {
	raw, err := json.Marshal(hs)
	if err != nil {
		return err
	}
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(len(raw)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err = w.Write(raw)
	return err
}

func ReadHandshake(r io.Reader) (Handshake, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Handshake{}, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > 64*1024 {
		return Handshake{}, fmt.Errorf("invalid handshake size %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return Handshake{}, err
	}
	var hs Handshake
	if err := json.Unmarshal(buf, &hs); err != nil {
		return Handshake{}, err
	}
	if hs.Magic != ProtocolMagic {
		return Handshake{}, fmt.Errorf("protocol mismatch: %q", hs.Magic)
	}
	return hs, nil
}

func (fw *FrameWriter) SendEnter(x, y int32) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var buf [9]byte
	buf[0] = OpEnter
	binary.BigEndian.PutUint32(buf[1:5], uint32(x))
	binary.BigEndian.PutUint32(buf[5:9], uint32(y))
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendLeave() error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if err := fw.bw.WriteByte(OpLeave); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendMouseAbs(x, y int32) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var buf [9]byte
	buf[0] = OpMouseAbs
	binary.BigEndian.PutUint32(buf[1:5], uint32(x))
	binary.BigEndian.PutUint32(buf[5:9], uint32(y))
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendMouseButton(btn uint8, down bool) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var d uint8
	if down {
		d = 1
	}
	buf := [3]byte{OpMouseButton, btn, d}
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendMouseWheel(dy, dx int16) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var buf [5]byte
	buf[0] = OpMouseWheel
	binary.BigEndian.PutUint16(buf[1:3], uint16(dy))
	binary.BigEndian.PutUint16(buf[3:5], uint16(dx))
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendKey(vk uint16, down, extended bool) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var flags uint8
	if down {
		flags |= KeyFlagDown
	}
	if extended {
		flags |= KeyFlagExtended
	}
	var buf [4]byte
	buf[0] = OpKey
	binary.BigEndian.PutUint16(buf[1:3], vk)
	buf[3] = flags
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendClipboard(text string) error {
	if len(text) == 0 || len(text) > 4*1024*1024 {
		return nil
	}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var hdr [5]byte
	hdr[0] = OpClipboard
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(text)))
	if _, err := fw.bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := fw.bw.WriteString(text); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendPing(nano int64) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var buf [9]byte
	buf[0] = OpPing
	binary.BigEndian.PutUint64(buf[1:9], uint64(nano))
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendPong(nano int64) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var buf [9]byte
	buf[0] = OpPong
	binary.BigEndian.PutUint64(buf[1:9], uint64(nano))
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendScreenInfo(w, h int32) error {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var buf [9]byte
	buf[0] = OpScreenInfo
	binary.BigEndian.PutUint32(buf[1:5], uint32(w))
	binary.BigEndian.PutUint32(buf[5:9], uint32(h))
	if _, err := fw.bw.Write(buf[:]); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) sendJSONPacket(op uint8, v any) error {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) == 0 || len(raw) > 1024*1024 {
		return err
	}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var hdr [5]byte
	hdr[0] = op
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(raw)))
	if _, err := fw.bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := fw.bw.Write(raw); err != nil {
		return err
	}
	return fw.bw.Flush()
}

func (fw *FrameWriter) SendClipboardFiles(refs []ClipFileRef) error {
	if len(refs) == 0 {
		return nil
	}
	return fw.sendJSONPacket(OpClipboardFiles, refs)
}

func (fw *FrameWriter) SendHandoff(p handoff.Payload) error {
	return fw.sendJSONPacket(OpHandoff, p)
}
