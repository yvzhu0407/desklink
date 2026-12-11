//go:build !windows

package handoff

import "os/exec"

func ExecuteOnClient(p Payload, _ string, _ int, _ string) error {
	if p.Kind == KindURL && p.URL != "" {
		return exec.Command("open", p.URL).Start()
	}
	return nil
}
