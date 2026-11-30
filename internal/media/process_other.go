//go:build !unix

package media

import "os/exec"

func configureProcessGroup(cmd *exec.Cmd) {
	// Windows 暂由 exec.CommandContext 默认终止当前子进程。
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
