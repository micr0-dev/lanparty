//go:build windows

package lanparty

import (
	"fmt"
	"os/exec"
)

func newCommand(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...)
}

// runCmd is a helper to run shell commands
func runCmd(name string, args ...string) error {
	cmd := newCommand(name, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %s", err, string(output))
	}
	return nil
}

// IsAdmin checks if the process is running as administrator
func IsAdmin() bool {
	// Try to open a privileged file that only admins can access
	_, err := exec.Command("net", "session").Output()
	return err == nil
}
