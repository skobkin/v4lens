package device

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// maxHolderNames caps the reported holder process names so a pathological
// /proc cannot flood the status line.
const maxHolderNames = 3

// HolderNames returns the process names (comm) holding node open, best
// effort, excluding our own PID. Unreadable entries (permission denied,
// vanished processes, races) are silently skipped. This identifies
// processes with an open fd on the node — NOT necessarily the owner of the
// active stream — so callers must present the names as best-effort
// diagnostic detail, never as definitive attribution of camera usage, and
// never as evidence for the Busy state itself (ARCHITECTURE §9: process
// probing must not claim comprehensive knowledge of external users).
// procRoot is normally "/proc"; tests inject a fixture.
func HolderNames(procRoot, node string) []string {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}

	self := strconv.Itoa(os.Getpid())
	seen := map[string]bool{}
	var names []string

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		pid := entry.Name()

		if _, err := strconv.Atoi(pid); err != nil {
			continue // not a PID directory
		}

		if pid == self {
			continue
		}

		if !pidHoldsNode(procRoot, pid, node) {
			continue
		}

		comm, err := readComm(procRoot, pid)
		if err != nil || comm == "" || seen[comm] {
			continue
		}

		seen[comm] = true
		names = append(names, comm)

		if len(names) >= maxHolderNames {
			break
		}
	}

	return names
}

// pidHoldsNode reports whether any fd of one process links to node.
func pidHoldsNode(procRoot, pid, node string) bool {
	fds, err := os.ReadDir(filepath.Join(procRoot, pid, "fd"))
	if err != nil {
		return false
	}

	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join(procRoot, pid, "fd", fd.Name()))
		if err != nil {
			continue // fd closed between readdir and readlink
		}

		// A deleted-file suffix is appended by the kernel for unlinked
		// targets; strip it so the comparison stays exact.
		target = strings.TrimSuffix(target, " (deleted)")

		if target == node {
			return true
		}
	}

	return false
}

// readComm reads one process name (trimmed).
func readComm(procRoot, pid string) (string, error) {
	b, err := os.ReadFile(filepath.Join(procRoot, pid, "comm")) //nolint:gosec // path is /proc plus a numeric PID directory name
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(b)), nil
}
