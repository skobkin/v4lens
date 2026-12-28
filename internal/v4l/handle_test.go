package v4l

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"git.skobk.in/skobkin/v4lens/internal/domain"
)

func TestClassifyNodeReportsBusyOpen(t *testing.T) {
	orig := openNode
	t.Cleanup(func() { openNode = orig })

	openNode = func(name string, _ int, _ fs.FileMode) (*os.File, error) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: unix.EBUSY}
	}

	if _, err := ClassifyNode("/dev/video9"); !errors.Is(err, domain.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
}
