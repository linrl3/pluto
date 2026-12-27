package control

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

func DefaultSocket() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pluto", "pluto.sock"), nil
}

// Listen reserves the socket before any jobs start. An existing path may
// belong to another instance, so even stale sockets require manual removal.
func Listen(path string) (net.Listener, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, fmt.Errorf("socket directory %q must be a private directory owned by the current user (mode 0700)", dir)
	}

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if errors.Is(err, syscall.EADDRINUSE) {
		return nil, fmt.Errorf("%w (remove the file only after verifying it is a stale socket)", err)
	}
	if err != nil {
		return nil, err
	}
	ln.SetUnlinkOnClose(false)
	bound, err := os.Lstat(path)
	if err != nil {
		ln.Close()
		return nil, err
	}
	if bound.Mode()&os.ModeSocket == 0 {
		ln.Close()
		return nil, fmt.Errorf("socket path %q changed during startup", path)
	}
	s := &socketListener{ln, path, bound}
	if err := os.Chmod(path, 0600); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

type socketListener struct {
	net.Listener
	path  string
	bound os.FileInfo
}

func (s *socketListener) Close() error {
	if err := s.Listener.Close(); err != nil {
		return err
	}
	// A file or a new listener could have replaced the original socket.
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSocket == 0 || !os.SameFile(s.bound, info) {
		return err
	}
	return os.Remove(s.path)
}
