// Package daemon runs the control loop: it reads the temperatures, keeps the link to the cooler, and passes
// what happens to package control.
package daemon

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
	"github.com/YukinaMochizuki/bs3d/internal/control"
	"github.com/YukinaMochizuki/bs3d/internal/metrics"
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
	"github.com/YukinaMochizuki/bs3d/internal/sensor"
)

const (
	beat = time.Second
	// reopen is how often a cooler that is gone is looked for.
	reopen = 2 * time.Second
	// silence is how long the cooler, which reports twice a second, may say nothing before the link counts
	// as dead.
	silence = 3 * time.Second
	// goodbye is how long to wait at the end for the cooler to go back to its own gear before telling it
	// again, and goodbyes how often it is told.
	goodbye  = time.Second
	goodbyes = 4
	// gap is the least time between two reports; the cooler drops the second one otherwise.
	gap = 10 * time.Millisecond
)

// Daemon is what Run needs.
type Daemon struct {
	Config  config.Config
	Version string
	Readers []sensor.Reader // one per source of Config
	Open    func() (io.ReadWriteCloser, error)
	Metrics *metrics.Exporter
	Alive   func() // called every second while the loop runs
	Log     func(format string, args ...any)
}

// link is an open connection to the cooler.
type link struct {
	port   io.ReadWriteCloser
	frames chan protocol.Frame // closed when the port fails
	done   chan struct{}       // closed by us
	err    error               // why frames was closed
}

func newLink(port io.ReadWriteCloser) *link {
	l := &link{port: port, frames: make(chan protocol.Frame), done: make(chan struct{})}
	go func() {
		defer close(l.frames)
		buf := make([]byte, 64)
		for {
			n, err := port.Read(buf)
			if err != nil {
				l.err = err
				return
			}
			f, err := protocol.Decode(buf[:n])
			if err != nil {
				continue // not for us; if it is all that comes, the link counts as silent
			}
			select {
			case l.frames <- f:
			case <-l.done:
				return
			}
		}
	}()
	return l
}

func (l *link) close() {
	close(l.done)
	_ = l.port.Close()
}

type loop struct {
	*Daemon
	demand  *control.Demand
	machine *control.Machine

	link      *link
	heard     time.Time // the last status, or when the link was opened
	lastOpen  time.Time
	missing   string // why there is no link, as last logged
	connects  int
	watches   []*sensor.Watch
	lastState map[string]control.State
}

// Run controls the fan until ctx ends, and then hands it back to the cooler.
func (d *Daemon) Run(ctx context.Context) {
	l := &loop{
		Daemon: d, demand: control.NewDemand(d.Config), machine: control.NewMachine(d.Config.ManualFor, d.Log),
		lastState: map[string]control.State{},
	}
	for i, r := range d.Readers {
		l.watches = append(l.watches, sensor.NewWatch(ctx, d.Config.Sources[i], d.Config.Interval, r))
	}
	tick := time.NewTicker(beat)
	defer tick.Stop()
	read := time.NewTicker(d.Config.Interval)
	defer read.Stop()

	l.connect()
	for {
		l.publish()
		var frames chan protocol.Frame
		if l.link != nil {
			frames = l.link.frames
		}
		select {
		case <-ctx.Done():
			l.release()
			return
		case <-read.C:
			l.read()
		case f, ok := <-frames:
			if !ok {
				l.disconnect(l.link.err)
				break
			}
			if _, ok := f.(protocol.Status); ok {
				l.heard = time.Now()
			}
			l.machine.Frame(time.Now(), f)
		case <-tick.C:
			d.Alive()
			if l.link != nil && time.Since(l.heard) >= silence {
				l.disconnect(errors.New("it stopped reporting"))
			}
			if l.link == nil && time.Since(l.lastOpen) >= reopen {
				l.connect()
			}
		}
		l.act()
	}
}

// read takes every source's latest reading, once each has had its chance to give one.
func (l *loop) read() {
	r := make([]control.Reading, len(l.watches))
	for i, w := range l.watches {
		var ok bool
		if r[i].Temp, r[i].Err, ok = w.Latest(); !ok {
			return
		}
	}
	l.update(r)
}

func (l *loop) update(r []control.Reading) {
	l.machine.SetWant(l.demand.Update(time.Now(), r))
	for _, s := range l.demand.Sources() {
		if l.lastState[s.Name] == s.State {
			continue
		}
		l.lastState[s.Name] = s.State
		if s.State == control.Readable {
			l.Log("source %s: %.0f°C", s.Name, s.Temp)
		} else {
			l.Log("source %s: %v", s.Name, s.Err)
		}
	}
}

func (l *loop) connect() {
	l.lastOpen = time.Now()
	port, err := l.Open()
	if err != nil {
		if err.Error() != l.missing { // once, not every two seconds
			l.missing = err.Error()
			l.Log("waiting for the cooler: %v", err)
		}
		return
	}
	l.missing = ""
	l.link, l.heard = newLink(port), l.lastOpen
	l.connects++
	l.machine.Connected()
	l.Log("connected to the cooler")
}

func (l *loop) disconnect(err error) {
	l.link.close()
	l.link = nil
	l.machine.Disconnected()
	l.Log("lost the cooler: %v", err)
}

func (l *loop) act() {
	if c, ok := l.machine.Next(time.Now()); ok {
		l.send(c)
	}
}

func (l *loop) send(c protocol.Command) {
	report, err := c.Encode()
	if err != nil {
		l.Log("%v", err)
		return
	}
	if _, err := l.link.port.Write(report); err != nil {
		l.disconnect(err)
	}
}

func (l *loop) publish() {
	l.Metrics.Set(metrics.State{
		Version: l.Version, Config: l.Config.Hash, Control: l.machine.Snapshot(), Sources: l.demand.Sources(), Connects: l.connects,
	})
}

// release sends the cooler back to its own gear and waits for it to say so.
func (l *loop) release() {
	if l.link == nil {
		return
	}
	defer func() {
		if l.link != nil {
			l.link.close()
		}
	}()
	c, ok := l.machine.Release()
	if !ok {
		return
	}
	for range goodbyes {
		time.Sleep(gap)
		l.send(c)
		if l.link == nil || l.gone() {
			return
		}
	}
	l.Log("the cooler did not confirm that it is back on its own gear")
}

// gone waits for the cooler to say that it has left realtime mode, or for the link to end.
func (l *loop) gone() bool {
	timeout := time.After(goodbye)
	for {
		select {
		case f, ok := <-l.link.frames:
			if !ok {
				return true
			}
			if s, ok := f.(protocol.Status); ok && !s.Realtime {
				l.Log("the cooler is back on its own gear")
				return true
			}
		case <-timeout:
			return false
		}
	}
}
