package daemon

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
	"github.com/YukinaMochizuki/bs3d/internal/fakecooler"
	"github.com/YukinaMochizuki/bs3d/internal/metrics"
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
	"github.com/YukinaMochizuki/bs3d/internal/sensor"
)

// port is a connection to a simulated cooler that reports every 500 ms.
type port struct {
	mu      *sync.Mutex
	cooler  *fakecooler.Cooler
	mute    bool
	wrote   time.Time
	drop    int // how many commands to lose
	onWrite func(*fakecooler.Cooler)
	out     chan []byte
	gone    chan struct{}
	once    sync.Once
}

func (p *port) Read(b []byte) (int, error) {
	select {
	case r := <-p.out:
		return copy(b, r), nil
	case <-p.gone:
		return 0, errors.New("no such device")
	}
}

// Write drops what comes too soon after the last report, as the cooler does.
func (p *port) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	soon := time.Since(p.wrote) < 5*time.Millisecond
	p.wrote = time.Now()
	if soon || p.drop > 0 {
		p.drop--
		return len(b), nil
	}
	reply := p.cooler.Receive(b)
	if p.onWrite != nil {
		p.onWrite(p.cooler)
	}
	go p.push(reply)
	return len(b), nil
}

func (p *port) push(r []byte) {
	select {
	case p.out <- r:
	case <-p.gone:
	}
}

func (p *port) Close() error {
	p.once.Do(func() { close(p.gone) })
	return nil
}

type world struct {
	mu        sync.Mutex
	cooler    *fakecooler.Cooler
	present   bool
	mute      bool
	port      *port
	opens     int
	temp      float64
	hang      bool
	hangOther bool
	alive     int
}

func (w *world) do(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f()
}

func (w *world) open() (io.ReadWriteCloser, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.present {
		return nil, errors.New("not there")
	}
	w.opens++
	p := &port{mu: &w.mu, cooler: w.cooler, mute: w.mute, out: make(chan []byte), gone: make(chan struct{})}
	w.port = p
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-t.C:
			case <-p.gone:
				return
			}
			w.mu.Lock()
			r, mute := w.cooler.Status(), p.mute
			w.mu.Unlock()
			if !mute {
				p.push(r)
			}
		}
	}()
	return p, nil
}

func (w *world) Read() (float64, error) {
	for {
		w.mu.Lock()
		temp, hang := w.temp, w.hang
		w.mu.Unlock()
		if !hang {
			return temp, nil
		}
		time.Sleep(time.Second)
	}
}

// other is a second source, always cool, that hangs when it is told to.
type other struct{ *world }

func (o other) Read() (float64, error) {
	for o.hanging() {
		time.Sleep(time.Second)
	}
	return 30, nil
}

func (w *world) hanging() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hangOther
}

// run starts a daemon whose curves go from 1000 RPM at 40°C to 4000 at 70.
func run(t *testing.T, test func(w *world, stop func())) {
	t.Helper()
	cfg, err := config.Parse([]byte(`
smoothing: {rise: 0s, fall: 0s}
sources:
  - {name: a, kind: hwmon, chip: x, label: x, curve: [{temp: 40, rpm: 1000}, {temp: 70, rpm: 4000}]}
  - {name: b, kind: hwmon, chip: x, label: y, curve: [{temp: 40, rpm: 1000}, {temp: 70, rpm: 4000}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		w := &world{cooler: fakecooler.New(), present: true, temp: 50}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			(&Daemon{
				Config: cfg, Readers: []sensor.Reader{w, other{w}}, Open: w.open, Metrics: new(metrics.Exporter),
				Alive: func() { w.do(func() { w.alive++ }) }, Log: t.Logf,
			}).Run(ctx)
		}()
		stop := func() { cancel(); <-done }
		test(w, stop)
		w.do(func() { w.hang, w.hangOther = false, false })
		stop()
		time.Sleep(2 * time.Second) // for a hanging read to end
	})
}

func (w *world) speed(t *testing.T, realtime bool, rpm int) {
	t.Helper()
	w.do(func() {
		c := *w.cooler
		if got := lastRPM(&c); c.Realtime != realtime || got != rpm {
			t.Errorf("cooler: realtime %v at %d RPM, want %v at %d", c.Realtime, got, realtime, rpm)
		}
	})
}

func lastRPM(c *fakecooler.Cooler) int {
	b := c.Status()
	return int(b[8]) | int(b[9])<<8
}

func TestControlsAndHandsBack(t *testing.T) {
	run(t, func(w *world, stop func()) {
		time.Sleep(5 * time.Second)
		w.speed(t, true, 2000)
		w.do(func() { w.temp = 65 })
		time.Sleep(5 * time.Second)
		w.speed(t, true, 3500)
		stop()
		w.speed(t, false, 2400)
		w.do(func() {
			if w.alive < 9 {
				t.Errorf("alive %d times in 10 s", w.alive)
			}
		})
	})
}

func TestReconnects(t *testing.T) {
	run(t, func(w *world, _ func()) {
		time.Sleep(5 * time.Second)
		w.do(func() { w.present = false; w.cooler.PowerCycle(); _ = w.port.Close() })
		time.Sleep(time.Minute)
		w.speed(t, false, 2400)
		w.do(func() { w.present = true })
		time.Sleep(6 * time.Second)
		w.speed(t, true, 2000)
	})
}

// A node that opens but never reports is given up for the next try.
func TestSilentLinkIsReplaced(t *testing.T) {
	run(t, func(w *world, _ func()) {
		time.Sleep(5 * time.Second)
		w.do(func() { w.port.mute, w.mute = true, true; w.cooler.PowerCycle() })
		time.Sleep(10 * time.Second)
		w.do(func() {
			if w.opens < 3 {
				t.Errorf("opened %d times", w.opens)
			}
			w.mute = false
		})
		time.Sleep(10 * time.Second)
		w.speed(t, true, 2000)
	})
}

func TestButtonAndHeat(t *testing.T) {
	run(t, func(w *world, _ func()) {
		time.Sleep(5 * time.Second)
		w.do(w.cooler.LongPress)
		time.Sleep(time.Hour)
		w.speed(t, false, 0)
		w.do(func() { w.temp = 75 })
		time.Sleep(6 * time.Second)
		w.speed(t, true, 4000)
	})
}

// A sensor that hangs in the kernel must not stop the loop, and the others keep working.
func TestHangingSensor(t *testing.T) {
	run(t, func(w *world, _ func()) {
		time.Sleep(5 * time.Second)
		w.do(func() { w.hangOther, w.alive = true, 0 })
		time.Sleep(30 * time.Second)
		w.speed(t, true, 2400)
		w.do(func() {
			if w.alive < 29 {
				t.Errorf("alive %d times in 30 s", w.alive)
			}
			w.cooler.LongPress()
		})
		time.Sleep(time.Minute)
		w.speed(t, false, 0)
		w.do(func() { w.temp = 75 })
		time.Sleep(6 * time.Second)
		w.speed(t, true, 4000)

		w.do(func() { w.temp, w.hangOther = 50, false })
		time.Sleep(6 * time.Second)
		w.speed(t, true, 2000)
	})
}

// With nothing left to read, a cooler that was switched off is switched on again.
func TestBlind(t *testing.T) {
	run(t, func(w *world, _ func()) {
		time.Sleep(5 * time.Second)
		w.do(func() { w.cooler.LongPress(); w.hang, w.hangOther = true, true })
		time.Sleep(35 * time.Second)
		w.speed(t, true, 3200)
	})
}

// The last thing the cooler hears must arrive, even right after another command, and even at the third try.
func TestHandsBackInTheEnd(t *testing.T) {
	run(t, func(w *world, stop func()) {
		synctest.Wait() // connected
		speeds := make(chan struct{}, 10)
		w.do(func() {
			w.temp = 60
			w.port.onWrite = func(c *fakecooler.Cooler) {
				if c.Got[len(c.Got)-1].Code() == protocol.SetRPM {
					speeds <- struct{}{}
				}
			}
		})
		<-speeds
		start := time.Now()
		stop()
		w.speed(t, false, 2400)
		if took := time.Since(start); took >= goodbye {
			t.Errorf("took %s: the first command to leave realtime mode was lost", took)
		}
	})
	run(t, func(w *world, stop func()) {
		time.Sleep(5 * time.Second)
		w.do(func() { w.port.drop = 2 })
		stop()
		w.speed(t, false, 2400)
	})
}
