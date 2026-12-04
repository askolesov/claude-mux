package backend

import (
	"os/exec"
	"strconv"
	"strings"
)

// procArgs is a process's command line, as ps reports it (split at spaces).
func procArgs(pid int) []string {
	out, err := exec.Command("ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return nil
	}
	return strings.Fields(string(out))
}
