// Package install puts bs3d on a host as a systemd service, from outside or inside a container.
package install

import (
	"bytes"
	"context"
	_ "embed" // the unit
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
)

// Unit is the service's name.
const Unit = "bs3d.service"

//go:embed bs3d.service
var unitFile []byte

// Where things go, below the root.
const (
	binaryPath = "usr/local/bin/bs3d"
	configPath = "etc/bs3d/config.yaml"
	unitPath   = "etc/systemd/system/" + Unit
)

// trial is how long the service must stay up to count as installed.
const trial = 10 * time.Second

// Systemd is the part of the host's service manager that is used.
type Systemd interface {
	Reload(context.Context) error
	Enable(ctx context.Context, unit string) error
	// Restart waits for the service to report that it is ready, or fails.
	Restart(ctx context.Context, unit string) error
	// Remove stops a service and takes it out of the boot.
	Remove(ctx context.Context, unit string) error
	// Active says whether a service is running, and as which process.
	Active(ctx context.Context, unit string) (running bool, pid uint32, err error)
}

// Options says what to install and where.
type Options struct {
	Root   string // the host's root directory
	Binary string // the program to install
	Config string // the configuration to install
}

// file is one file to install. While an installation is under way, the version before it is kept beside it, so
// putting it back takes no disk space; an empty one means there was none. One that is still there at the start
// is from an installation that was cut off, and stays the version to go back to.
type file struct {
	path string
	mode os.FileMode
	want []byte
}

func (f file) beside(suffix string) string {
	return filepath.Join(filepath.Dir(f.path), "."+filepath.Base(f.path)+suffix)
}
func (f file) next() string { return f.beside(".new") }
func (f file) old() string  { return f.beside(".old") }

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Install brings the host to the given program and configuration, and restarts the service only if something
// changed or it does not run. The configuration is checked before anything is touched. If the service does not
// stay up, what was there before is put back, which may be nothing, and an error returned.
func Install(ctx context.Context, sd Systemd, o Options, log func(format string, args ...any)) error {
	conf, err := os.ReadFile(o.Config)
	if err != nil {
		return err
	}
	if _, err := config.Parse(conf); err != nil {
		return fmt.Errorf("%s: %w; nothing was changed", o.Config, err)
	}
	binary, err := os.ReadFile(o.Binary)
	if err != nil {
		return err
	}
	if err := directories(o.Root); err != nil {
		return err
	}

	var changed []file
	for _, f := range []file{
		{binaryPath, 0o755, binary},
		{configPath, 0o644, conf},
		{unitPath, 0o644, unitFile},
	} {
		f.path = filepath.Join(o.Root, f.path)
		now, err := os.ReadFile(f.path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err != nil || !bytes.Equal(now, f.want) || exists(f.old()) {
			changed = append(changed, f)
		}
	}

	if len(changed) == 0 {
		if err := stays(ctx, sd); err == nil {
			log("bs3d is up to date and running")
			return nil
		}
		log("bs3d is up to date but not running, starting it")
		return start(ctx, sd)
	}

	for i, f := range changed {
		if err := stage(f); err != nil {
			for _, f := range changed[:i+1] {
				err = errors.Join(err, os.RemoveAll(f.next()))
			}
			return err // what is kept beside the files stays: it may be from an installation that was cut off
		}
	}
	err = replace(changed, log)
	if err == nil {
		err = start(ctx, sd)
	}
	if err != nil {
		log("it failed, putting back what was there: %v", err)
		// ctx may be what ended.
		back, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return errors.Join(err, putBack(back, sd, filepath.Join(o.Root, unitPath), changed))
	}
	log("bs3d is installed and running")
	return discard(changed)
}

// directories checks that the places to install to are there. In a container a missing one means a forgotten
// mount, and creating it would install into the container.
func directories(root string) error {
	conf := filepath.Join(root, filepath.Dir(configPath))
	if filepath.Clean(root) == "/" {
		if err := os.MkdirAll(conf, 0o755); err != nil {
			return err
		}
	}
	for _, p := range []string{binaryPath, configPath, unitPath} {
		dir := filepath.Join(root, filepath.Dir(p))
		if st, err := os.Stat(dir); err != nil {
			return fmt.Errorf("%w; in a container, is it mounted? Nothing was changed", err)
		} else if !st.IsDir() {
			return fmt.Errorf("%s is not a directory; nothing was changed", dir)
		}
	}
	return nil
}

// stage writes the new version beside the current one, and keeps the current one to go back to.
func stage(f file) error {
	if err := os.RemoveAll(f.next()); err != nil {
		return err
	}
	w, err := os.OpenFile(f.next(), os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
	if err != nil {
		return err
	}
	_, err = w.Write(f.want)
	if err := errors.Join(err, w.Chmod(f.mode), w.Sync(), w.Close()); err != nil {
		return err
	}
	switch {
	case exists(f.old()):
		return nil
	case exists(f.path):
		return os.Link(f.path, f.old())
	}
	return os.WriteFile(f.old(), nil, f.mode)
}

// had says whether there was a version of a staged file before.
func (f file) had() bool {
	st, err := os.Stat(f.old())
	return err == nil && st.Size() > 0
}

// replace moves the staged files into place, each in one step.
func replace(changed []file, log func(format string, args ...any)) error {
	for _, f := range changed {
		if err := os.Rename(f.next(), f.path); err != nil {
			return err
		}
		log("wrote %s", f.path)
	}
	return nil
}

// discard removes what an installation kept beside the files.
func discard(changed []file) error {
	var errs []error
	for _, f := range changed {
		errs = append(errs, os.RemoveAll(f.next()), os.RemoveAll(f.old()))
	}
	return errors.Join(errs...)
}

func start(ctx context.Context, sd Systemd) error {
	if err := sd.Reload(ctx); err != nil {
		return err
	}
	if err := sd.Enable(ctx, Unit); err != nil {
		return err
	}
	if err := sd.Restart(ctx, Unit); err != nil {
		return err
	}
	return stays(ctx, sd)
}

// stays checks that the service runs, and is still the same process a while later.
func stays(ctx context.Context, sd Systemd) error {
	was, first, err := sd.Active(ctx, Unit)
	if err != nil {
		return err
	}
	if was {
		select {
		case <-time.After(trial):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	running, pid, err := sd.Active(ctx, Unit)
	if err != nil {
		return err
	}
	if !was || !running || pid != first {
		return fmt.Errorf("%s does not stay up for %s; see journalctl -u %s", Unit, trial, Unit)
	}
	return nil
}

// putBack restores every file it can, and with them the service, if there was one.
func putBack(ctx context.Context, sd Systemd, unit string, changed []file) error {
	var errs []error
	existed := true
	for _, f := range changed {
		if f.path == unit {
			existed = f.had()
		}
	}
	if !existed { // while systemd still knows it
		errs = append(errs, sd.Remove(ctx, Unit))
	}
	for _, f := range changed {
		var err error
		if f.had() {
			err = os.Rename(f.old(), f.path)
		} else {
			err = os.RemoveAll(f.path)
		}
		if err == nil { // or else the next installation may still need it
			err = os.RemoveAll(f.old())
		}
		errs = append(errs, err, os.RemoveAll(f.next()))
	}
	errs = append(errs, sd.Reload(ctx))
	if existed {
		if err := sd.Restart(ctx, Unit); err != nil {
			errs = append(errs, fmt.Errorf("the previous version does not start either: %w", err))
		}
	}
	return errors.Join(errs...)
}
