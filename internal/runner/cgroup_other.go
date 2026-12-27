//go:build !linux

package runner

import (
	"errors"
	"os/exec"
)

func configureGroup(_ *exec.Cmd, path string) (func(), error) {
	if path != "" {
		return nil, errors.New("cgroup requires Linux")
	}
	return func() {}, nil
}
