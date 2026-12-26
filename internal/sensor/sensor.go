// Package sensor reads temperatures. Sensors are looked up by name at every reading, since their numbers
// change from boot to boot and a drive or driver may come and go.
package sensor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
)

// ErrAbsent means there is nothing to read, and that this is fine: a GPU whose driver is not loaded.
var ErrAbsent = errors.New("not there")

// Reader reads one temperature, in °C. It may block for as long as the kernel likes; see Watch.
type Reader interface {
	Read() (float64, error)
}

// New makes the reader for a source.
func New(s config.Source) Reader {
	switch s.Kind {
	case config.KindThermalZone:
		return zone{root: "/", name: s.Zone}
	case config.KindHwmon:
		return hwmon{root: "/", chip: s.Chip, label: s.Label}
	case config.KindNvidia:
		return nvidia{root: "/", query: nvidiaSMI}
	}
	panic("sensor: unchecked kind " + s.Kind) // config refuses it
}

type zone struct{ root, name string }

func (z zone) Read() (float64, error) {
	types, _ := filepath.Glob(filepath.Join(z.root, "sys/class/thermal/thermal_zone*/type"))
	var found []string
	for _, p := range types {
		if text(p) == z.name {
			found = append(found, filepath.Join(filepath.Dir(p), "temp"))
		}
	}
	return hottest(found, "thermal zone "+z.name)
}

type hwmon struct{ root, chip, label string }

func (h hwmon) Read() (float64, error) {
	labels, _ := filepath.Glob(filepath.Join(h.root, "sys/class/hwmon/hwmon*/temp*_label"))
	var found []string
	for _, p := range labels {
		if text(filepath.Join(filepath.Dir(p), "name")) == h.chip && text(p) == h.label {
			found = append(found, strings.TrimSuffix(p, "_label")+"_input")
		}
	}
	return hottest(found, fmt.Sprintf("sensor %s/%s", h.chip, h.label))
}

func text(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

// hottest reads every file, in thousandths of a degree. One that cannot be read fails the whole reading:
// it might have been the hottest.
func hottest(files []string, what string) (float64, error) {
	if len(files) == 0 {
		return 0, fmt.Errorf("no %s", what)
	}
	top := math.Inf(-1)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
		milli, err := strconv.Atoi(string(bytes.TrimSpace(b)))
		if err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
		v, err := plausible(float64(milli) / 1000)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", what, err)
		}
		top = max(top, v)
	}
	return top, nil
}

// plausible refuses what a broken sensor says: a computer that is on is neither freezing nor boiling.
func plausible(v float64) (float64, error) {
	if !(v > 0 && v < 125) {
		return 0, fmt.Errorf("%g°C cannot be right", v)
	}
	return v, nil
}

const nvidiaTimeout = 5 * time.Second

type nvidia struct {
	root  string
	query func(context.Context) ([]byte, error)
}

// nvidiaSMI runs one short query. Keeping one open would keep the driver from being unloaded.
func nvidiaSMI(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "nvidia-smi", "--query-gpu=temperature.gpu", "--format=csv,noheader,nounits")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("nvidia-smi: %w: %s", err, bytes.TrimSpace(out))
	}
	return out, nil
}

// loaded looks before nvidia-smi is run: running it could load a driver that was unloaded on purpose.
func (n nvidia) loaded() bool {
	if _, err := os.Stat(filepath.Join(n.root, "proc/driver/nvidia/version")); err != nil {
		return false
	}
	cards, _ := filepath.Glob(filepath.Join(n.root, "proc/driver/nvidia/gpus/*"))
	return len(cards) > 0
}

func (n nvidia) Read() (float64, error) {
	if !n.loaded() {
		return 0, ErrAbsent
	}
	ctx, cancel := context.WithTimeout(context.Background(), nvidiaTimeout)
	defer cancel()
	out, err := n.query(ctx)
	if err != nil {
		return 0, err
	}
	top := math.Inf(-1)
	for line := range strings.Lines(string(out)) {
		v, err := strconv.ParseFloat(strings.TrimSpace(line), 64)
		if err == nil {
			v, err = plausible(v)
		}
		if err != nil {
			return 0, fmt.Errorf("nvidia-smi said %q: %w", strings.TrimSpace(line), err)
		}
		top = max(top, v)
	}
	if math.IsInf(top, -1) {
		return 0, errors.New("nvidia-smi said nothing")
	}
	return top, nil
}

// hung is how much longer than its interval a source may take before it counts as unreadable.
const hung = 15 * time.Second

// Watch reads one source again and again on its own, so that a read that hangs in the kernel, on a failing
// drive for one, holds up neither the fan nor the other sources.
type Watch struct {
	reader       Reader
	every, retry time.Duration
	started      time.Time

	mu    sync.Mutex
	done  time.Time // when the last read ended
	value float64
	err   error
}

// NewWatch starts reading until ctx ends: a source every interval, but a GPU less often, because each run of
// nvidia-smi costs CPU time.
func NewWatch(ctx context.Context, s config.Source, interval time.Duration, r Reader) *Watch {
	w := &Watch{reader: r, every: interval, retry: interval, started: time.Now()}
	if s.Kind == config.KindNvidia {
		w.every = max(interval, 10*time.Second)
	}
	go w.run(ctx)
	return w
}

func (w *Watch) run(ctx context.Context) {
	for {
		v, err := w.reader.Read()
		w.mu.Lock()
		w.done, w.value, w.err = time.Now(), v, err
		w.mu.Unlock()
		wait := w.every
		if err != nil {
			wait = w.retry // soon, so that one failure is not taken for a fault
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

// Latest is the last reading, never waiting for the next. ok is false while there has been no answer yet and
// it is too early to call that a fault.
func (w *Watch) Latest() (v float64, err error, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	last := w.done
	if last.IsZero() {
		last = w.started
	}
	if time.Since(last) > w.every+hung {
		return 0, errors.New("reading it hangs"), true
	}
	return w.value, w.err, !w.done.IsZero()
}
