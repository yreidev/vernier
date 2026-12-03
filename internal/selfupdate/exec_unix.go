//go:build unix

package selfupdate

import (
	"errors"
	"os"
	"os/signal"
	"syscall"
)

func execSelf(exe string, argv []string, env []string) error {
	return syscall.Exec(exe, argv, env)
}

func signalReloadSupervisor(pid int) error {
	return syscall.Kill(pid, syscall.SIGUSR2)
}

func signalGracefulStop(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Signal(syscall.SIGTERM)
}

func registerSupervisorSignals(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR2)
}

func isReloadSignal(sig os.Signal) bool {
	return sig == syscall.SIGUSR2
}

func isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
