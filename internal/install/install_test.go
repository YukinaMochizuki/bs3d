package install

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
)

// fakeSystemd runs whatever is installed; a binary that says "bad" does not start, one that says "crash"
// starts and keeps being restarted.
type fakeSystemd struct {
	root     string
	running  bool
	crashing bool
	pid      uint32
	restarts int
	enabled  bool
	onStart  func()
	loaded   string // the program that runs
}

func (f *fakeSystemd) Reload(ctx context.Context) error { return ctx.Err() }

func (f *fakeSystemd) Enable(context.Context, string) error {
	f.enabled = true
	return nil
}

func (f *fakeSystemd) Remove(context.Context, string) error {
	f.enabled, f.running, f.crashing = false, false, false
	return nil
}

func (f *fakeSystemd) Restart(ctx context.Context, _ string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.restarts++
	f.pid++
	b, err := os.ReadFile(filepath.Join(f.root, binaryPath))
	f.running = err == nil && string(b) != "bad"
	f.crashing = string(b) == "crash"
	f.loaded = string(b)
	if f.onStart != nil {
		f.onStart()
	}
	if !f.running {
		return errors.New("failed")
	}
	return ctx.Err()
}

func (f *fakeSystemd) Active(context.Context, string) (bool, uint32, error) {
	if f.crashing {
		f.pid++
	}
	return f.running, f.pid, nil
}

const conf = "sources: [{name: a, kind: nvidia, curve: [{temp: 40, rpm: 1000}]}]\n"

func setup(t *testing.T) (*fakeSystemd, Options, func(binary, config string) error) {
	t.Helper()
	dir := t.TempDir()
	o := Options{Root: filepath.Join(dir, "host"), Binary: filepath.Join(dir, "bs3d"), Config: filepath.Join(dir, "config.yaml")}
	sd := &fakeSystemd{root: o.Root}
	for _, d := range []string{"usr/local/bin", "etc/bs3d", "etc/systemd/system"} {
		if err := os.MkdirAll(filepath.Join(o.Root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return sd, o, func(binary, config string) error {
		if err := errors.Join(os.WriteFile(o.Binary, []byte(binary), 0o644), os.WriteFile(o.Config, []byte(config), 0o644)); err != nil {
			t.Fatal(err)
		}
		return Install(context.Background(), sd, o, t.Logf)
	}
}

func read(t *testing.T, root, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallAndUpgrade(t *testing.T) {
	sd, o, install := setup(t)
	synctest.Test(t, func(t *testing.T) {
		if err := install("v1", conf); err != nil {
			t.Fatal(err)
		}
		if !sd.enabled || !sd.running || sd.restarts != 1 {
			t.Errorf("%+v", sd)
		}
		if st, err := os.Stat(filepath.Join(o.Root, binaryPath)); err != nil || st.Mode().Perm() != 0o755 {
			t.Errorf("%v, %v", st, err)
		}
		if err := install("v1", conf); err != nil || sd.restarts != 1 {
			t.Errorf("nothing new: %v, %d restarts", err, sd.restarts)
		}
		sd.running = false
		if err := install("v1", conf); err != nil || sd.restarts != 2 {
			t.Errorf("stopped by someone: %v, %d restarts", err, sd.restarts)
		}
		if err := install("v2", conf+"# new\n"); err != nil || sd.restarts != 3 {
			t.Errorf("upgrade: %v, %d restarts", err, sd.restarts)
		}
		if read(t, o.Root, binaryPath) != "v2" || read(t, o.Root, configPath) != conf+"# new\n" {
			t.Error("not upgraded")
		}
	})
}

func TestBadConfigTouchesNothing(t *testing.T) {
	sd, o, install := setup(t)
	if err := install("v1", "sources: []"); err == nil {
		t.Error("accepted")
	}
	if got := installed(t, o.Root); len(got) != 0 || sd.restarts != 0 {
		t.Errorf("something was done: %v, %d restarts", got, sd.restarts)
	}
}

// installed lists every file below root, hidden ones included.
func installed(t *testing.T, root string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		got[rel] = read(t, root, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFailedUpgradeGoesBack(t *testing.T) {
	for _, binary := range []string{"bad", "crash"} {
		t.Run(binary, func(t *testing.T) {
			sd, o, install := setup(t)
			synctest.Test(t, func(t *testing.T) {
				if err := install("v1", conf); err != nil {
					t.Fatal(err)
				}
				before := installed(t, o.Root)
				if len(before) != 3 {
					t.Errorf("left behind: %v", before)
				}
				if err := install(binary, conf+"# new\n"); err == nil {
					t.Error("reported as installed")
				}
				if got := installed(t, o.Root); !maps.Equal(got, before) || sd.loaded != "v1" || sd.crashing {
					t.Errorf("not put back: %+v, %v", sd, got)
				}
			})
		})
	}
}

// A first install that fails leaves nothing, least of all a service that is restarted for ever. Trying the
// same again must fail again, not find it "up to date".
func TestFailedFirstInstallLeavesNothing(t *testing.T) {
	for _, binary := range []string{"bad", "crash"} {
		t.Run(binary, func(t *testing.T) {
			sd, o, install := setup(t)
			synctest.Test(t, func(t *testing.T) {
				for range 2 {
					if err := install(binary, conf); err == nil {
						t.Error("reported as installed")
					}
					if got := installed(t, o.Root); len(got) != 0 || sd.enabled || sd.running {
						t.Errorf("left behind: %+v, %v", sd, got)
					}
				}
			})
		})
	}
}

func TestUnchangedButCrashingIsAnError(t *testing.T) {
	sd, _, install := setup(t)
	synctest.Test(t, func(t *testing.T) {
		if err := install("v1", conf); err != nil {
			t.Fatal(err)
		}
		sd.crashing = true
		sd.onStart = func() { sd.crashing = true }
		if err := install("v1", conf); err == nil {
			t.Error("reported as running")
		}
	})
}

// The installer dies between writing the files and restarting the service: the next one finishes the job.
func TestInterruptedUpgradeIsFinished(t *testing.T) {
	for _, tc := range []struct{ next, loaded string }{{"v2", "v2"}, {"bad", "v1"}} {
		t.Run(tc.next, func(t *testing.T) {
			sd, o, install := setup(t)
			synctest.Test(t, func(t *testing.T) {
				if err := install("v1", conf); err != nil {
					t.Fatal(err)
				}
				f := file{filepath.Join(o.Root, binaryPath), 0o755, []byte(tc.next)}
				if err := errors.Join(stage(f), replace([]file{f}, t.Logf)); err != nil {
					t.Fatal(err)
				}
				err := install(tc.next, conf)
				if (err == nil) != (tc.loaded == tc.next) || sd.loaded != tc.loaded || read(t, o.Root, binaryPath) != tc.loaded {
					t.Errorf("%v, %+v", err, sd)
				}
				if got := installed(t, o.Root); len(got) != 3 {
					t.Errorf("left behind: %v", got)
				}
			})
		})
	}
}

func TestCancelledUpgradeGoesBack(t *testing.T) {
	sd, o, install := setup(t)
	synctest.Test(t, func(t *testing.T) {
		if err := install("v1", conf); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(o.Binary, []byte("v2"), 0o644); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		sd.onStart = cancel
		if err := Install(ctx, sd, o, t.Logf); !errors.Is(err, context.Canceled) {
			t.Errorf("%v", err)
		}
		if sd.loaded != "v1" || read(t, o.Root, binaryPath) != "v1" {
			t.Errorf("not put back: %+v", sd)
		}
	})
}

func TestMissingMountIsRefused(t *testing.T) {
	for _, dir := range []string{"usr/local/bin", "etc/bs3d", "etc/systemd/system"} {
		sd, o, install := setup(t)
		if err := os.RemoveAll(filepath.Join(o.Root, dir)); err != nil {
			t.Fatal(err)
		}
		if err := install("v1", conf); err == nil || sd.restarts != 0 || len(installed(t, o.Root)) != 0 {
			t.Errorf("%s: %v, %+v", dir, err, sd)
		}
	}
}

// The same with nothing there before: if the version does not start, the next installer removes it again.
func TestInterruptedFirstInstallIsRemovedIfItFails(t *testing.T) {
	sd, o, install := setup(t)
	synctest.Test(t, func(t *testing.T) {
		for path, body := range map[string][]byte{binaryPath: []byte("crash"), configPath: []byte(conf), unitPath: unitFile} {
			f := file{filepath.Join(o.Root, path), 0o644, body}
			if err := errors.Join(stage(f), replace([]file{f}, t.Logf)); err != nil {
				t.Fatal(err)
			}
		}
		if err := install("crash", conf); err == nil {
			t.Error("reported as installed")
		}
		if got := installed(t, o.Root); len(got) != 0 || sd.enabled || sd.running {
			t.Errorf("left behind: %+v, %v", sd, got)
		}
	})
}

// An interrupted upgrade, then an installer that cannot even stage its files: the one after that still knows.
func TestFailedStagingKeepsTheWayBack(t *testing.T) {
	sd, o, install := setup(t)
	synctest.Test(t, func(t *testing.T) {
		if err := install("v1", conf); err != nil {
			t.Fatal(err)
		}
		f := file{filepath.Join(o.Root, binaryPath), 0o755, []byte("v2")}
		if err := errors.Join(stage(f), replace([]file{f}, t.Logf)); err != nil {
			t.Fatal(err)
		}
		// Nobody can create a file in /proc, root included.
		dir := filepath.Join(o.Root, "etc/bs3d")
		if err := errors.Join(os.Rename(dir, dir+".x"), os.Symlink("/proc/self", dir)); err != nil {
			t.Fatal(err)
		}
		if err := install("v2", conf); err == nil || sd.loaded != "v1" {
			t.Fatalf("staged in /proc? %v, %+v", err, sd)
		}
		if err := errors.Join(os.Remove(dir), os.Rename(dir+".x", dir)); err != nil {
			t.Fatal(err)
		}
		if err := install("v2", conf); err != nil || sd.loaded != "v2" {
			t.Errorf("%v, %+v", err, sd)
		}
	})
}
