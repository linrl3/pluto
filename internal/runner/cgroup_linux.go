package runner

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// Join a pre-provisioned cgroup at fork, before any user code can run.
// Never move or kill other processes in a shared hierarchy.
func configureGroup(cmd *exec.Cmd, path string) (func(), error) {
	if path == "" {
		return func() {}, nil
	}
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, fmt.Errorf("open cgroup: %w", err)
	}
	cmd.SysProcAttr.UseCgroupFD = true
	cmd.SysProcAttr.CgroupFD = int(dir.Fd())
	return func() { dir.Close() }, nil
}
