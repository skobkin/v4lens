package device

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// fakeProc builds a /proc-like fixture: one PID directory per spec entry.
type procSpec struct {
	pid     int
	fdLinks map[string]string // fd name -> link target
	comm    string
	mode    os.FileMode // 0 = default; used to make entries unreadable
}

func fakeProc(t *testing.T, specs ...procSpec) string {
	t.Helper()

	root := t.TempDir()

	for _, s := range specs {
		dir := filepath.Join(root, strconv.Itoa(s.pid))

		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		if s.mode != 0 {
			if err := os.Chmod(dir, s.mode); err != nil {
				t.Fatalf("chmod: %v", err)
			}

			continue
		}

		for fd, target := range s.fdLinks {
			if err := os.Symlink(target, filepath.Join(dir, "fd", fd)); err != nil {
				t.Fatalf("symlink: %v", err)
			}
		}

		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(s.comm+"\n"), 0o600); err != nil {
			t.Fatalf("write comm: %v", err)
		}
	}

	return root
}

func TestHolderNamesFindsComm(t *testing.T) {
	root := fakeProc(t,
		procSpec{pid: 42, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "obs"},
		procSpec{pid: 99, fdLinks: map[string]string{"4": "/dev/video1"}, comm: "cheese"},
	)

	got := HolderNames(root, "/dev/video0")

	if len(got) != 1 || got[0] != "obs" {
		t.Fatalf("holders = %v, want [obs]", got)
	}
}

func TestHolderNamesExcludesSelf(t *testing.T) {
	root := fakeProc(t,
		procSpec{pid: os.Getpid(), fdLinks: map[string]string{"3": "/dev/video0"}, comm: "v4lens.test"},
	)

	if got := HolderNames(root, "/dev/video0"); got != nil {
		t.Fatalf("holders = %v, want nil (own PID excluded)", got)
	}
}

func TestHolderNamesToleratesUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory; nothing to assert")
	}

	root := fakeProc(t,
		procSpec{pid: 7, mode: 0o000},
		procSpec{pid: 42, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "obs"},
	)

	got := HolderNames(root, "/dev/video0")

	if len(got) != 1 || got[0] != "obs" {
		t.Fatalf("holders = %v, want [obs] with unreadable PID skipped", got)
	}
}

func TestHolderNamesDeletedSuffix(t *testing.T) {
	root := fakeProc(t,
		procSpec{pid: 42, fdLinks: map[string]string{"3": "/dev/video0 (deleted)"}, comm: "obs"},
	)

	got := HolderNames(root, "/dev/video0")

	if len(got) != 1 || got[0] != "obs" {
		t.Fatalf("holders = %v, want [obs] (deleted suffix stripped)", got)
	}
}

func TestHolderNamesDedupesAndCaps(t *testing.T) {
	root := fakeProc(t,
		procSpec{pid: 1, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "obs"},
		procSpec{pid: 2, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "obs"},
		procSpec{pid: 3, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "ffmpeg"},
		procSpec{pid: 4, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "mpv"},
		procSpec{pid: 5, fdLinks: map[string]string{"3": "/dev/video0"}, comm: "cheese"},
	)

	got := HolderNames(root, "/dev/video0")

	if len(got) != maxHolderNames || got[0] != "obs" || got[1] != "ffmpeg" || got[2] != "mpv" {
		t.Fatalf("holders = %v, want [obs ffmpeg mpv] (deduped, capped)", got)
	}
}
