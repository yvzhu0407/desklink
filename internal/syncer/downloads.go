package syncer

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type FileInfo struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
}

type fileRecord struct {
	Size    int64
	ModTime int64
}

type DownloadsTracker struct {
	mu          sync.Mutex
	dir         string
	baseline    map[string]fileRecord
	knownSynced map[string]fileRecord
	inFlight    map[string]bool
	lastSynced  string
	syncedCount int
	onActivity  func()
}

func NewDownloadsTracker(dir string, onActivity func()) *DownloadsTracker {
	return &DownloadsTracker{
		dir:         dir,
		baseline:    make(map[string]fileRecord),
		knownSynced: make(map[string]fileRecord),
		inFlight:    make(map[string]bool),
		onActivity:  onActivity,
	}
}

func IsTempFileName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~$") {
		return true
	}
	lower := strings.ToLower(name)
	for _, sfx := range []string{".crdownload", ".part", ".tmp", ".download", ".partial", ".opdownload"} {
		if strings.HasSuffix(lower, sfx) {
			return true
		}
	}
	return false
}

func UniqueDestination(dir, rawName string) string {
	baseName := filepath.Base(rawName)
	if baseName == "" || baseName == "." || baseName == ".." {
		baseName = fmt.Sprintf("transfer-%d.bin", time.Now().Unix())
	}
	ext := filepath.Ext(baseName)
	stem := strings.TrimSuffix(baseName, ext)
	candidate := filepath.Join(dir, baseName)
	for i := 1; i < 1000; i++ {
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
	}
	return candidate
}

func scanRegular(dir string) map[string]fileRecord {
	res := make(map[string]fileRecord)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return res
	}
	for _, e := range entries {
		if e.IsDir() || IsTempFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		res[e.Name()] = fileRecord{
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
		}
	}
	return res
}

func (t *DownloadsTracker) ListFiles() ([]FileInfo, error) {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || IsTempFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		out = append(out, FileInfo{
			Name:    e.Name(),
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime > out[j].ModTime })
	return out, nil
}

func (t *DownloadsTracker) CaptureBaseline() {
	snap := scanRegular(t.dir)
	t.mu.Lock()
	t.baseline = snap
	t.knownSynced = make(map[string]fileRecord)
	t.inFlight = make(map[string]bool)
	t.mu.Unlock()
}

func (t *DownloadsTracker) Stats() (int, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.syncedCount, t.lastSynced
}

func (t *DownloadsTracker) MarkSynced(name string, size, modTimeMs int64) {
	t.mu.Lock()
	rec := fileRecord{Size: size, ModTime: modTimeMs}
	t.knownSynced[name] = rec
	t.baseline[name] = rec
	t.lastSynced = name
	t.syncedCount++
	t.mu.Unlock()
	if t.onActivity != nil {
		t.onActivity()
	}
}

func (t *DownloadsTracker) SaveIncoming(rawName string, modTimeMs int64, r io.Reader) (string, error) {
	name := filepath.Base(rawName)
	if name == "" || name == "." || name == ".." || IsTempFileName(name) {
		return "", fmt.Errorf("invalid filename")
	}

	t.mu.Lock()
	t.inFlight[name] = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.inFlight, name)
		t.mu.Unlock()
	}()

	dest := filepath.Join(t.dir, name)
	tmp := filepath.Join(t.dir, fmt.Sprintf(".dlsync-%d-%s.part", time.Now().UnixNano(), name))

	fp, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	written, copyErr := io.Copy(fp, r)
	closeErr := fp.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return "", copyErr
		}
		return "", closeErr
	}

	if st, err := os.Stat(dest); err == nil && !st.IsDir() {
		if st.Size() == written {
			_ = os.Remove(tmp)
			if modTimeMs <= 0 {
				modTimeMs = st.ModTime().UnixMilli()
			}
			t.MarkSynced(name, written, modTimeMs)
			return name, nil
		}
		dest = UniqueDestination(t.dir, name)
		name = filepath.Base(dest)
	}

	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}

	if modTimeMs > 0 {
		mt := time.UnixMilli(modTimeMs)
		_ = os.Chtimes(dest, mt, mt)
	} else if st, err := os.Stat(dest); err == nil {
		modTimeMs = st.ModTime().UnixMilli()
	}

	t.MarkSynced(name, written, modTimeMs)
	return name, nil
}

func (t *DownloadsTracker) PendingLocalUploads() []FileInfo {
	curMap := scanRegular(t.dir)
	nowMs := time.Now().UnixMilli()

	t.mu.Lock()
	defer t.mu.Unlock()

	var pending []FileInfo
	for name, cur := range curMap {
		if t.inFlight[name] || nowMs-cur.ModTime < 600 {
			continue
		}
		if ks, ok := t.knownSynced[name]; ok && ks.Size == cur.Size && ks.ModTime == cur.ModTime {
			continue
		}
		if bs, ok := t.baseline[name]; ok && bs.Size == cur.Size && bs.ModTime == cur.ModTime {
			continue
		}
		pending = append(pending, FileInfo{
			Name:    name,
			Size:    cur.Size,
			ModTime: cur.ModTime,
		})
	}
	return pending
}
