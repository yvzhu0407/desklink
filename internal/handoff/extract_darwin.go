//go:build darwin

package handoff

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

func runAppleScript(timeout time.Duration, script string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

type frontAppInfo struct {
	Name     string
	BundleID string
	PID      int
}

func queryTargetOrFrontApp(targetPID int) (frontAppInfo, error) {
	var script string
	if targetPID > 0 {
		script = fmt.Sprintf(`
tell application "System Events"
	set pList to (every application process whose unix id is %d)
	if (count of pList) is 0 then
		set p to first application process whose frontmost is true
	else
		set p to item 1 of pList
	end if
	return (name of p) & "\n" & (bundle identifier of p)
end tell`, targetPID)
	} else {
		script = `
tell application "System Events"
	set p to first application process whose frontmost is true
	return (name of p) & "\n" & (bundle identifier of p)
end tell`
	}
	out, err := runAppleScript(1800*time.Millisecond, script)
	if err != nil {
		return frontAppInfo{}, err
	}
	parts := strings.SplitN(out, "\n", 2)
	info := frontAppInfo{Name: strings.TrimSpace(parts[0]), PID: targetPID}
	if len(parts) == 2 {
		info.BundleID = strings.TrimSpace(parts[1])
	}
	return info, nil
}

func isBrowserBundle(bundleID string) (string, string) {
	switch strings.ToLower(bundleID) {
	case "com.google.chrome", "com.google.chrome.canary":
		return "chromium", "Google Chrome"
	case "com.microsoft.edgemac":
		return "chromium", "Microsoft Edge"
	case "com.brave.browser":
		return "chromium", "Brave Browser"
	case "company.thebrowser.browser":
		return "arc", "Arc"
	case "com.apple.safari", "com.apple.safaritechnologypreview":
		return "safari", "Safari"
	}
	return "", ""
}

// CaptureActiveWindow inspects the given PID (or frontmost macOS app if targetPID <= 0),
// extracting:
//  1. Active browser tab URL (Level 1), optionally closing the source tab to free Mac memory;
//  2. Open local document file via AXDocument (Level 2a), optionally closing the source window;
//  3. Desktop application identity (Level 2b), optionally quitting/closing source app.
func CaptureActiveWindow(targetPID int, closeSource bool) (Payload, error) {
	app, err := queryTargetOrFrontApp(targetPID)
	if err != nil {
		return Payload{}, err
	}
	lowerBundle := strings.ToLower(app.BundleID)
	if lowerBundle == "com.desklink.app" || lowerBundle == "com.apple.finder" {
		// If Finder has a selected file, handoff that selected file!
		if lowerBundle == "com.apple.finder" {
			if p, ok := extractFinderSelection(); ok {
				return p, nil
			}
		}
		return Payload{}, fmt.Errorf("当前窗口无需投放")
	}

	// Level 1: Browser active tab URL handoff
	if kind, appTitle := isBrowserBundle(app.BundleID); kind != "" {
		tabURL, err := extractAndMaybeCloseBrowserTab(kind, appTitle, closeSource)
		if err == nil && (strings.HasPrefix(tabURL, "http://") || strings.HasPrefix(tabURL, "https://")) {
			return Payload{
				Kind:     KindURL,
				URL:      tabURL,
				AppName:  app.Name,
				BundleID: app.BundleID,
			}, nil
		}
	}

	// Level 2a: Document-backed window (WPS, Word, Excel, Preview, PDF, Editors, Media players...)
	if docPath := extractAXDocumentPath(app.Name); docPath != "" {
		if st, err := os.Stat(docPath); err == nil && !st.IsDir() && st.Size() <= 500*1024*1024 {
			if closeSource {
				closeFrontWindowOfProcess(app.Name)
			}
			return Payload{
				Kind:      KindFile,
				AppName:   app.Name,
				BundleID:  app.BundleID,
				FileName:  st.Name(),
				FileSize:  st.Size(),
				LocalPath: docPath,
			}, nil
		}
	}

	// Level 2b: General desktop application handoff (Feishu/Lark, WeChat, Notion, Figma, VS Code, Postman...)
	if closeSource && shouldQuitHeavyAppOnHandoff(lowerBundle) {
		_ = exec.Command("/usr/bin/osascript", "-e", fmt.Sprintf(`tell application id %q to quit`, app.BundleID)).Start()
	}
	return Payload{
		Kind:     KindApp,
		AppName:  app.Name,
		BundleID: app.BundleID,
	}, nil
}

func extractFinderSelection() (Payload, bool) {
	script := `
tell application "Finder"
	set sel to selection
	if (count of sel) > 0 then
		return POSIX path of ((item 1 of sel) as alias)
	end if
end tell
return ""`
	p, err := runAppleScript(1500*time.Millisecond, script)
	if err != nil || p == "" {
		return Payload{}, false
	}
	st, err := os.Stat(p)
	if err != nil || st.IsDir() || st.Size() > 500*1024*1024 {
		return Payload{}, false
	}
	return Payload{
		Kind:      KindFile,
		AppName:   "Finder",
		BundleID:  "com.apple.finder",
		FileName:  st.Name(),
		FileSize:  st.Size(),
		LocalPath: p,
	}, true
}

func extractAndMaybeCloseBrowserTab(kind, appName string, closeTab bool) (string, error) {
	var script string
	switch kind {
	case "chromium":
		closeStmt := ""
		if closeTab {
			closeStmt = "close active tab of front window"
		}
		script = fmt.Sprintf(`
tell application %q
	if (count of windows) is 0 then return ""
	set u to URL of active tab of front window
	if u starts with "http://" or u starts with "https://" then
		%s
	end if
	return u
end tell`, appName, closeStmt)

	case "safari":
		closeStmt := ""
		if closeTab {
			closeStmt = "close current tab of front window"
		}
		script = fmt.Sprintf(`
tell application "Safari"
	if (count of windows) is 0 then return ""
	set u to URL of current tab of front window
	if u starts with "http://" or u starts with "https://" then
		%s
	end if
	return u
end tell`, closeStmt)

	case "arc":
		closeStmt := ""
		if closeTab {
			closeStmt = "tell active tab of front window to close"
		}
		script = fmt.Sprintf(`
tell application "Arc"
	if (count of windows) is 0 then return ""
	set u to URL of active tab of front window
	if u starts with "http://" or u starts with "https://" then
		%s
	end if
	return u
end tell`, closeStmt)
	}
	return runAppleScript(2*time.Second, script)
}

func extractAXDocumentPath(procName string) string {
	script := fmt.Sprintf(`
tell application "System Events"
	tell process %q
		if (count of windows) > 0 then
			try
				return value of attribute "AXDocument" of window 1
			end try
		end if
	end tell
end tell
return ""`, procName)
	raw, err := runAppleScript(1500*time.Millisecond, script)
	if err != nil || raw == "" || raw == "missing value" {
		return ""
	}
	if strings.HasPrefix(raw, "file://") {
		if u, err := url.Parse(raw); err == nil && u.Path != "" {
			if decoded, err := url.PathUnescape(u.Path); err == nil {
				return decoded
			}
			return u.Path
		}
	}
	if strings.HasPrefix(raw, "/") {
		return raw
	}
	return ""
}

func closeFrontWindowOfProcess(procName string) {
	script := fmt.Sprintf(`
tell application "System Events"
	tell process %q
		if (count of windows) > 0 then
			try
				click (first button of window 1 whose subrole is "AXCloseButton")
			end try
		end if
	end tell
end tell`, procName)
	_, _ = runAppleScript(1200*time.Millisecond, script)
}

func shouldQuitHeavyAppOnHandoff(lowerBundle string) bool {
	for _, kw := range []string{"lark", "feishu", "dingtalk", "notion", "figma", "postman", "apifox"} {
		if strings.Contains(lowerBundle, kw) {
			return true
		}
	}
	return false
}
