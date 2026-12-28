// Command v4lens runs the V4Lens camera configuration tray application.
//
// Preferences and logging come up before anything else; the device app and
// the main window are wired here. Tray, single-instance and autostart
// integration land with the platform phase.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"

	"git.skobk.in/skobkin/v4lens/internal/app"
	"git.skobk.in/skobkin/v4lens/internal/buildinfo"
	"git.skobk.in/skobkin/v4lens/internal/config"
	"git.skobk.in/skobkin/v4lens/internal/device"
	"git.skobk.in/skobkin/v4lens/internal/domain"
	"git.skobk.in/skobkin/v4lens/internal/logging"
	"git.skobk.in/skobkin/v4lens/internal/platform"
	"git.skobk.in/skobkin/v4lens/internal/preview"
	"git.skobk.in/skobkin/v4lens/internal/profile"
	"git.skobk.in/skobkin/v4lens/internal/ui"
	"git.skobk.in/skobkin/v4lens/internal/v4l"
)

func main() {
	// Resolved before anything can replace the binary: after an update the
	// running file is no longer the one installed under its name.
	executable, resolveErr := resolveExecutable()

	restart, err := run(executable, resolveErr)
	if err != nil {
		os.Exit(1)
	}

	// run has returned, so its deferred calls released the single-instance
	// lock, closed the activation server and the log: the new process can
	// take them over.
	if restart {
		if err := relaunch(executable, (*exec.Cmd).Start); err != nil {
			reportRestartFailure(err)
			os.Exit(1)
		}
	}
}

// resolveExecutable returns the symlink-free path of the running binary.
func resolveExecutable() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve executable symlinks: %w", err)
	}

	return resolved, nil
}

// relaunch starts executable without waiting for it. The startup arguments
// are not repeated: the restart was requested from a visible dialog, so the
// window must not start hidden (--background) either.
func relaunch(executable string, start func(*exec.Cmd) error) error {
	cmd := exec.Command(executable) // #nosec G204 -- restarting this very program
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := start(cmd); err != nil {
		return fmt.Errorf("start %s: %w", executable, err)
	}

	return nil
}

// reportRestartFailure reports a failed relaunch. run has closed the log
// file by now, so the error goes to stderr and the default slog handler.
func reportRestartFailure(err error) {
	slog.Error("restart after update", "err", err)

	_, _ = fmt.Fprintf(os.Stderr, "v4lens: restart after update: %v\n", err)
}

func run(executable string, resolveErr error) (restart bool, err error) {
	background := flag.Bool("background", false, "start with the main window hidden (tray only)")
	flag.Parse()

	dirs := platform.NewDirs()

	prefs, err := config.NewStore(dirs.AppConfigFile()).Load()
	if err != nil {
		// No logger exists yet, and per ARCHITECTURE §12 startup must not
		// fail because of configuration problems; continue with defaults.
		prefs = config.Default()
	}

	mgr := logging.New(logging.Options{
		Level:  prefs.LogLevel,
		ToFile: prefs.LogToFile,
		Path:   dirs.LogFile(),
	})
	defer func() { _ = mgr.Close() }()

	logger := mgr.Logger()

	if reason := mgr.DegradedReason(); reason != "" {
		logger.Warn("file logging unavailable, using stderr", "reason", reason)
	}

	logger.Info("v4lens starting",
		"version", buildinfo.Version,
		"build_date", buildinfo.BuildDate,
		"config", dirs.AppConfigFile(),
	)

	// Reported only now, so that it reaches the log.
	if resolveErr != nil {
		logger.Warn("resolve executable path; restart after an update is unavailable", "err", resolveErr)

		executable = ""
	}

	// Single instance (flock): a second launch forwards activation to the
	// running one and exits successfully.
	lock, err := platform.AcquireInstanceLock(dirs)
	if err != nil {
		if errors.Is(err, platform.ErrInstanceAlreadyRunning) {
			logger.Info("another instance is running, forwarding activation")

			if err := platform.ForwardActivation(dirs); err != nil {
				logger.Warn("activation forward failed", "err", err)

				return false, err
			}

			return false, nil
		}

		logger.Error("instance lock failed", "err", err)

		return false, err
	}

	defer func() {
		if err := lock.Release(); err != nil {
			logger.Warn("release instance lock", "err", err)
		}
	}()

	// The preview manager closes over the app variable to break the
	// construction cycle: the app is built with the manager as its
	// StreamOwner, while the manager's opener resolves through the app.
	var application *app.App

	previews := preview.NewManager(func(ctx context.Context, key string, cfg device.StreamConfig) (device.Stream, error) {
		return application.OpenStream(ctx, key, cfg)
	}, logger)

	application, err = app.New(app.Options{
		Config:               config.NewStore(dirs.AppConfigFile()),
		Profiles:             profile.NewStore(dirs.ProfilesRoot(), logger),
		Log:                  logger,
		StreamOwner:          previews,
		AutomaticStreamOwner: previews.RunningOnly(),
		OpenBackend: func(identity domain.DeviceIdentity) (device.Handle, error) {
			ep := identity.CaptureEndpoint()

			return v4l.NewHandle(ep.Node)
		},
		Roots:    device.DefaultRoots(v4l.ClassifyNode),
		Holders:  func(node string) []string { return device.HolderNames("/proc", node) },
		Activity: previews,
	})
	if err != nil {
		logger.Error("app bootstrap failed", "err", err)

		return false, err
	}

	// Second-instance activation flows through the bus: the HTTP handler
	// goroutine never touches Fyne directly.
	activationSrv, err := platform.StartActivationServer(dirs, logger, func() {
		application.Bus().Publish(app.ActivationRequested{})
	})
	if err != nil {
		logger.Warn("activation server unavailable", "err", err)
	} else {
		defer func() {
			if err := activationSrv.Close(); err != nil {
				logger.Warn("close activation server", "err", err)
			}
		}()
	}

	defer application.Stop()

	// ui.Run subscribes the window to the bus and starts the application
	// layer afterwards, so initial discovery events reach the UI.
	return ui.Run(application, previews, dirs, *background, executable, logger, mgr.SetLevel), nil
}
