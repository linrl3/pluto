package runner

import "syscall"

// NOTE_EXIT distinguishes a stopped child from one that actually exited.
func observeExit(pid int) error {
	fd, err := syscall.Kqueue()
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	var change syscall.Kevent_t
	syscall.SetKevent(&change, pid, syscall.EVFILT_PROC, syscall.EV_ADD|syscall.EV_ONESHOT)
	change.Fflags = syscall.NOTE_EXIT
	var events [1]syscall.Kevent_t
	for {
		n, err := syscall.Kevent(fd, []syscall.Kevent_t{change}, events[:], nil)
		if err == nil && n > 0 && events[0].Flags&syscall.EV_ERROR != 0 {
			err = syscall.Errno(events[0].Data)
		}
		switch err {
		case syscall.ESRCH: // Already exited before registration.
			return nil
		case syscall.EINTR:
			continue
		default:
			return err
		}
	}
}
