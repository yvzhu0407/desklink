//go:build windows

package handoff

import (
	"desklink/internal/syncer"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modShell32       = windows.NewLazySystemDLL("shell32.dll")
	procShellExecute = modShell32.NewProc("ShellExecuteW")
)

const swShowNormal = 1

func shellOpen(target string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r, _, _ := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0,
		0,
		swShowNormal,
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecute failed (%d) for %s", r, target)
	}
	return nil
}

// ExecuteOnClient materializes a handoff Payload on Windows using Windows's own CPU/RAM.
func ExecuteOnClient(p Payload, remoteHost string, bridgePort int, downloadsDir string) error {
	switch p.Kind {
	case KindURL:
		if p.URL == "" {
			return nil
		}
		return shellOpen(p.URL)

	case KindFile:
		if p.FileToken == "" || remoteHost == "" {
			return nil
		}
		handoffDir := filepath.Join(downloadsDir, "DeskLink")
		_ = os.MkdirAll(handoffDir, 0o755)
		savedPath, err := pullStagedFile(remoteHost, bridgePort, p.FileToken, p.FileName, handoffDir)
		if err != nil {
			return err
		}
		return shellOpen(savedPath)

	case KindApp:
		return launchMatchedWindowsApp(p.AppName, p.BundleID)
	}
	return nil
}

func pullStagedFile(host string, port int, token, rawName, downloadsDir string) (string, error) {
	u := fmt.Sprintf(
		"http://%s/bridge/staged?token=%s",
		net.JoinHostPort(host, strconv.Itoa(port)),
		url.QueryEscape(token),
	)
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	name := filepath.Base(rawName)
	if name == "" || name == "." || name == ".." {
		name = "handoff-file"
	}
	dest := filepath.Join(downloadsDir, name)
	tmp := filepath.Join(downloadsDir, fmt.Sprintf(".dlhandoff-%d-%s.part", time.Now().UnixNano(), name))

	fp, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	written, copyErr := io.Copy(fp, resp.Body)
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
			return dest, nil
		}
		dest = syncer.UniqueDestination(downloadsDir, name)
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dest, nil
}

type appAliasRule struct {
	match    []string
	keywords []string
	webApp   string
}

var knownAppRules = []appAliasRule{
	{match: []string{"lark", "feishu", "飞书"}, keywords: []string{"飞书", "feishu", "lark"}, webApp: "https://www.feishu.cn/messenger/"},
	{match: []string{"xinwechat", "wechat", "微信"}, keywords: []string{"微信", "wechat"}},
	{match: []string{"wecom", "wxwork", "企业微信"}, keywords: []string{"企业微信", "wxwork", "wecom"}},
	{match: []string{"dingtalk", "钉钉"}, keywords: []string{"钉钉", "dingtalk"}},
	{match: []string{"wps", "kingsoft"}, keywords: []string{"wps"}},
	{match: []string{"vscode", "visual studio code"}, keywords: []string{"visual studio code", "vscode"}},
	{match: []string{"notion"}, keywords: []string{"notion"}, webApp: "https://www.notion.so"},
	{match: []string{"figma"}, keywords: []string{"figma"}, webApp: "https://www.figma.com"},
	{match: []string{"postman"}, keywords: []string{"postman"}},
	{match: []string{"apifox"}, keywords: []string{"apifox"}},
	{match: []string{"sublime"}, keywords: []string{"sublime"}},
	{match: []string{"qq"}, keywords: []string{"qq", "腾讯qq"}},
}

func launchMatchedWindowsApp(appName, bundleID string) error {
	combined := strings.ToLower(appName + " " + bundleID)
	var keywords []string
	var fallbackWeb string

	for _, rule := range knownAppRules {
		for _, m := range rule.match {
			if strings.Contains(combined, m) {
				keywords = append(keywords, rule.keywords...)
				if fallbackWeb == "" {
					fallbackWeb = rule.webApp
				}
				break
			}
		}
	}
	cleanApp := strings.ToLower(strings.TrimSpace(appName))
	if cleanApp != "" {
		keywords = append(keywords, cleanApp)
	}

	if lnk := findShortcutInStartMenu(keywords); lnk != "" {
		return shellOpen(lnk)
	}

	if fallbackWeb != "" {
		return openAsStandaloneWebApp(fallbackWeb)
	}
	return fmt.Errorf("未在 Windows 找到对应应用: %s", appName)
}

func findShortcutInStartMenu(keywords []string) string {
	if len(keywords) == 0 {
		return ""
	}
	roots := []string{
		filepath.Join(os.Getenv("USERPROFILE"), "Desktop"),
		filepath.Join(os.Getenv("APPDATA"), `Microsoft\Windows\Start Menu\Programs`),
		filepath.Join(os.Getenv("ProgramData"), `Microsoft\Windows\Start Menu\Programs`),
	}
	var best string
	for _, root := range roots {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || best != "" {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			if ext != ".lnk" && ext != ".url" {
				return nil
			}
			stem := strings.ToLower(strings.TrimSuffix(d.Name(), ext))
			if strings.Contains(stem, "uninstall") || strings.Contains(stem, "卸载") {
				return nil
			}
			for _, kw := range keywords {
				if kw != "" && (stem == kw || strings.Contains(stem, kw)) {
					best = path
					return fs.SkipAll
				}
			}
			return nil
		})
		if best != "" {
			return best
		}
	}
	return ""
}

func openAsStandaloneWebApp(targetURL string) error {
	candidates := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	}
	for _, bin := range candidates {
		if _, err := os.Stat(bin); err == nil {
			cmd := exec.Command(bin, "--app="+targetURL)
			cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			return cmd.Start()
		}
	}
	return shellOpen(targetURL)
}
