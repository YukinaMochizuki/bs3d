package sensor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
)

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestZone(t *testing.T) {
	root := tree(t, map[string]string{
		"sys/class/thermal/thermal_zone0/type": "acpitz",
		"sys/class/thermal/thermal_zone0/temp": "20000",
		"sys/class/thermal/thermal_zone7/type": "CASE",
		"sys/class/thermal/thermal_zone7/temp": "42050",
		"sys/class/thermal/thermal_zone8/type": "BAD",
		"sys/class/thermal/thermal_zone8/temp": "0",
	})
	if v, err := (zone{root, "CASE"}).Read(); err != nil || v != 42.05 {
		t.Errorf("CASE: %g, %v", v, err)
	}
	for _, name := range []string{"CAS", "BAD"} { // not there, and not plausible
		if v, err := (zone{root, name}).Read(); err == nil {
			t.Errorf("%s: %g", name, v)
		}
	}
}

func TestHwmonTakesTheHottestOfItsName(t *testing.T) {
	files := map[string]string{
		"sys/class/hwmon/hwmon0/name":        "nvme",
		"sys/class/hwmon/hwmon0/temp1_label": "Composite",
		"sys/class/hwmon/hwmon0/temp1_input": "41000",
		"sys/class/hwmon/hwmon0/temp2_label": "Sensor 1",
		"sys/class/hwmon/hwmon0/temp2_input": "90000",
		"sys/class/hwmon/hwmon3/name":        "nvme",
		"sys/class/hwmon/hwmon3/temp1_label": "Composite",
		"sys/class/hwmon/hwmon3/temp1_input": "57850",
		"sys/class/hwmon/hwmon4/name":        "other",
		"sys/class/hwmon/hwmon4/temp1_label": "Composite",
		"sys/class/hwmon/hwmon4/temp1_input": "99000",
	}
	s := hwmon{tree(t, files), "nvme", "Composite"}
	if v, err := s.Read(); err != nil || v != 57.85 {
		t.Errorf("%g, %v", v, err)
	}
	// One drive that cannot be read might be the hottest.
	delete(files, "sys/class/hwmon/hwmon0/temp1_input")
	s.root = tree(t, files)
	if v, err := s.Read(); err == nil {
		t.Errorf("a drive could not be read, got %g", v)
	}
}

var card = map[string]string{
	"proc/driver/nvidia/version":                       "NVRM",
	"proc/driver/nvidia/gpus/0000:01:00.0/information": "x",
}

func TestNvidiaIsNotRunWithoutItsDriver(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no driver": {},
		"no card":   {"proc/driver/nvidia/version": "NVRM"},
	} {
		n := nvidia{tree(t, files), func(context.Context) ([]byte, error) {
			t.Errorf("%s: nvidia-smi was run", name)
			return nil, nil
		}}
		if _, err := n.Read(); !errors.Is(err, ErrAbsent) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNvidia(t *testing.T) {
	root := tree(t, card)
	for answer, want := range map[string]float64{"48\n61\n": 61, "[N/A]\n": 0, "": 0, "50\n0\n": 0} {
		v, err := nvidia{root, func(context.Context) ([]byte, error) { return []byte(answer), nil }}.Read()
		if v != want || (err == nil) != (want > 0) || errors.Is(err, ErrAbsent) {
			t.Errorf("%q: %g, %v", answer, v, err)
		}
	}
}

type readerFunc func() (float64, error)

func (f readerFunc) Read() (float64, error) { return f() }

func TestWatch(t *testing.T) {
	for kind, every := range map[string]time.Duration{config.KindHwmon: 2 * time.Second, config.KindNvidia: 10 * time.Second} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var reads, broken, hang atomic.Int32
				free := make(chan struct{})
				w := NewWatch(t.Context(), config.Source{Kind: kind}, 2*time.Second, readerFunc(func() (float64, error) {
					reads.Add(1)
					if hang.Load() == 1 {
						<-free
					}
					if broken.Load() == 1 {
						return 0, errors.New("broken")
					}
					return 50, nil
				}))
				synctest.Wait()
				if v, err, ok := w.Latest(); v != 50 || err != nil || !ok {
					t.Errorf("%g, %v, %v", v, err, ok)
				}
				time.Sleep(time.Minute - time.Second)
				if n, want := reads.Load(), int32(time.Minute/every); n != want {
					t.Errorf("%d reads in a minute, want %d", n, want)
				}

				broken.Store(1)
				time.Sleep(every)
				broken.Store(0)
				if _, err, _ := w.Latest(); err == nil {
					t.Error("a failure is not shown")
				}
				time.Sleep(2 * time.Second) // whatever the source, a failure is followed up soon
				if _, err, _ := w.Latest(); err != nil {
					t.Error(err)
				}

				hang.Store(1)
				time.Sleep(2*every + hung)
				if v, err, ok := w.Latest(); err == nil || !ok {
					t.Errorf("hanging and still %g, %v", v, ok)
				}
				close(free)
				synctest.Wait()
				if _, err, _ := w.Latest(); err != nil {
					t.Errorf("answering again: %v", err)
				}
			})
		})
	}
}

func TestWatchThatNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		free := make(chan struct{})
		w := NewWatch(ctx, config.Source{}, 2*time.Second, readerFunc(func() (float64, error) { <-free; return 0, nil }))
		if _, _, ok := w.Latest(); ok {
			t.Error("an answer at once")
		}
		time.Sleep(18 * time.Second)
		if _, err, ok := w.Latest(); err == nil || !ok {
			t.Errorf("%v, %v", err, ok)
		}
		cancel()
		close(free)
	})
}
