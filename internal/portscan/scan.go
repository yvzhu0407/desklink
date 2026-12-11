package portscan

import "strings"

type Item struct {
	Port        int    `json:"port"`
	PID         int    `json:"pid"`
	ProcessName string `json:"processName"`
}

func IsIgnoredProcess(name string) bool {
	lower := strings.ToLower(strings.TrimSuffix(name, ".exe"))
	switch lower {
	case "controlcenter", "controlce", "rapportd", "mdnsresponder", "systemuiserver",
		"windowserver", "sharingd", "airplayxpchelper", "deskflow", "deskflow-core",
		"deskflow-daemon", "deskflow-studio", "desklink", "svchost", "system", "lsass",
		"wininit", "services", "spoolsv", "antigravity", "language_server_macos_arm",
		"qq", "qqexdoc", "wechat", "wechatappex", "wpscloudsvr", "wpsoffice",
		"lark", "larkhelper", "feishu", "orca", "clash-verge", "verge-mihomo",
		"uubooster", "atrust", "accessclient", "agy":
		return true
	}
	return false
}
