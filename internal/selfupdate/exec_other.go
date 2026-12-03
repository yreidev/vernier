//go:build !unix

package selfupdate

import (
	"os"
	"os/signal"
)

func execSelf(_ string, _ []string, _ []string) error {
	return ErrUnsupported
}

func signalReloadSupervisor(_ int) error {
	return ErrUnsupported
}

func signalGracefulStop(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	return proc.Kill()
}

func registerSupervisorSignals(ch chan<- os.Signal) {
	signal.Notify(ch, os.Interrupt)
}

func isReloadSignal(_ os.Signal) bool {
	return false
}

func isProcessAlive(_ int) bool {
	return false
}
