package media

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"

	"github.com/rs/zerolog/log"
	"golang.org/x/sys/unix"
)

// niceness leaves the CPU to the engine when both want it.
const niceness = 10

var warnLimits sync.Once

// limitProcess caps the memory and the file size of a program that has just started.
func limitProcess(pid int, memory, fileSize int64) {
	err := errors.Join(
		unix.Prlimit(pid, unix.RLIMIT_DATA, limit(memory), nil),
		unix.Prlimit(pid, unix.RLIMIT_FSIZE, limit(fileSize), nil),
		unix.Setpriority(unix.PRIO_PROCESS, pid, niceness),
	)
	// ESRCH: the program has already ended.
	if err != nil && !errors.Is(err, unix.ESRCH) {
		warnLimits.Do(func() { log.Warn().Err(err).Msg("the limits of ffmpeg could not be set") })
	}
}

func limit(n int64) *unix.Rlimit {
	return &unix.Rlimit{Cur: uint64(n), Max: uint64(n)} //nolint:gosec // G115: limits are positive
}

// fileTooLarge says if a program was stopped because a file passed its limit.
func fileTooLarge(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGXFSZ
}

// HideFromPrograms keeps the memory and the environment of this process, with its keys, from the
// programs it starts, which run as the same user.
func HideFromPrograms() {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		log.Warn().Err(err).Msg("the environment could not be hidden from ffmpeg and the browser")
	}
}
