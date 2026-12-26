package control

import (
	"slices"
	"testing"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/fakecooler"
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
)

// rig is a Machine wired to a simulated cooler, on a clock of its own.
type rig struct {
	t *testing.T
	*Machine
	cooler *fakecooler.Cooler
	now    time.Time
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, cooler: fakecooler.New(), now: t0}
	r.Machine = NewMachine(2*time.Hour, func(f string, a ...any) { t.Logf(f, a...) })
	r.SetWant(Want{RPM: 2000})
	return r
}

func (r *rig) feed(report []byte) {
	r.t.Helper()
	f, err := protocol.Decode(report)
	if err != nil {
		r.t.Fatal(err)
	}
	r.Frame(r.now, f)
}

func (r *rig) send() {
	r.t.Helper()
	if c, ok := r.Next(r.now); ok {
		b, err := c.Encode()
		if err != nil {
			r.t.Fatal(err)
		}
		r.feed(r.cooler.Receive(b))
	}
}

// run lets time pass, with a status every 500 ms as the real one does.
func (r *rig) run(d time.Duration) {
	r.t.Helper()
	for end := r.now.Add(d); r.now.Before(end); {
		r.now = r.now.Add(500 * time.Millisecond)
		r.feed(r.cooler.Status())
		r.send()
	}
}

func (r *rig) speed(want int) {
	r.t.Helper()
	s := r.Snapshot().Status
	if !s.Realtime || s.RPM != want {
		r.t.Errorf("fan: %+v, want %d RPM in realtime mode", s, want)
	}
}

func (r *rig) codes() []protocol.Code {
	var out []protocol.Code
	for _, c := range r.cooler.Got {
		out = append(out, c.Code())
	}
	return out
}

func TestFollowsTheWantedSpeed(t *testing.T) {
	r := newRig(t)
	r.send()
	if len(r.cooler.Got) != 0 {
		t.Error("sent something before being connected")
	}
	r.Connected()
	r.send()
	if len(r.cooler.Got) != 0 {
		t.Error("sent something to a cooler that has not said anything yet")
	}
	r.run(3 * time.Second)
	r.speed(2000)
	r.run(time.Minute)
	if got := r.codes(); !slices.Equal(got, []protocol.Code{protocol.EnterRealtime, protocol.SetRPM}) {
		t.Errorf("commands: %x; a cooler that does as told needs no more", got)
	}
	r.SetWant(Want{RPM: 4000, Urgent: true})
	r.run(2 * time.Second)
	r.speed(4000)
}

func TestNothingIsSentBeforeTemperaturesAreRead(t *testing.T) {
	r := newRig(t)
	r.SetWant(Want{})
	r.Connected()
	r.run(10 * time.Second)
	if len(r.cooler.Got) != 0 {
		t.Errorf("commands: %v", r.cooler.Got)
	}
}

func TestSpeedWaitsAfterRealtime(t *testing.T) {
	r := newRig(t)
	r.Connected()
	r.feed(r.cooler.Status())
	r.send() // enters realtime mode
	r.now = r.now.Add(100 * time.Millisecond)
	r.feed(r.cooler.Status())
	if c, ok := r.Next(r.now); ok {
		t.Errorf("%v only 100 ms after entering realtime mode", c)
	}
	r.now = r.now.Add(100 * time.Millisecond)
	if c, ok := r.Next(r.now); !ok || c.Code() != protocol.SetRPM {
		t.Errorf("after 200 ms: %v, %v", c, ok)
	}
}

func TestReconnectAppliesTheSpeedAgain(t *testing.T) {
	r := newRig(t)
	r.Connected()
	r.run(5 * time.Second)
	r.Disconnected()
	if s := r.Snapshot(); s.Connected || s.Seen {
		t.Errorf("%+v", s)
	}
	r.cooler.PowerCycle()
	r.now = r.now.Add(time.Minute)
	r.send()
	r.Connected()
	r.run(3 * time.Second)
	r.speed(2000)
}

func TestWakesACoolerFoundAsleep(t *testing.T) {
	r := newRig(t)
	r.cooler.LongPress()
	r.Connected()
	r.run(4 * time.Second)
	r.speed(2000)
}

func TestButtonMeansManual(t *testing.T) {
	for name, press := range map[string]func(*fakecooler.Cooler){
		"click": (*fakecooler.Cooler).Click,
		"off":   (*fakecooler.Cooler).LongPress,
		"gear 4": func(c *fakecooler.Cooler) {
			c.Click()
			c.Click()
			c.Click()
		},
	} {
		t.Run(name, func(t *testing.T) {
			start := func() *rig {
				r := newRig(t)
				r.Connected()
				r.run(5 * time.Second)
				press(r.cooler)
				r.cooler.Got = nil
				r.run(time.Second)
				if !r.Snapshot().Manual {
					t.Fatal("not manual")
				}
				return r
			}

			r := start()
			r.SetWant(Want{RPM: 3900})
			r.run(2*time.Hour - 2*time.Second)
			if len(r.cooler.Got) != 0 {
				t.Errorf("sent %v in the manual period", r.cooler.Got)
			}
			r.run(6 * time.Second)
			r.speed(3900)
			if r.Snapshot().Manual {
				t.Error("still manual")
			}

			r = start()
			r.SetWant(Want{RPM: 4000, Urgent: true})
			r.run(4 * time.Second)
			r.speed(4000)

			r = start()
			r.Disconnected()
			r.cooler.PowerCycle()
			r.Connected()
			r.run(3 * time.Second)
			r.speed(2000)
		})
	}
}

// Pressing on within the manual period, off and on again, does not end it.
func TestMoreClicksStayManual(t *testing.T) {
	r := newRig(t)
	r.Connected()
	r.run(5 * time.Second)
	r.cooler.LongPress()
	r.run(time.Minute)
	r.cooler.Click()
	r.run(time.Minute)
	if s := r.Snapshot(); !s.Manual || s.Status.Asleep || s.Status.Realtime {
		t.Errorf("%+v", s)
	}
}

// A bs3d that is replaced tells the cooler to leave realtime mode, and the next one may see that happen.
func TestPredecessorLeavingIsNotAPress(t *testing.T) {
	r := newRig(t)
	r.cooler.Realtime = true
	r.Connected()
	r.feed(r.cooler.Status())
	c, ok := r.Next(r.now)
	if !ok || c.Code() != protocol.EnterRealtime {
		t.Fatalf("%v, %v", c, ok)
	}
	// One more old status, then the predecessor's exit, and only then our command arrives.
	r.now = r.now.Add(100 * time.Millisecond)
	r.feed(r.cooler.Status())
	r.cooler.Realtime = false
	r.now = r.now.Add(100 * time.Millisecond)
	r.feed(r.cooler.Status())
	if r.Snapshot().Manual {
		t.Fatal("taken for a press of the button")
	}
	r.run(6 * time.Second)
	r.speed(2000)
}

func TestRetriesSlowDown(t *testing.T) {
	r := newRig(t)
	r.cooler.Deaf = true
	r.Connected()
	r.run(10 * time.Minute)
	if n := len(r.cooler.Got); n < 5 || n > 30 {
		t.Errorf("%d commands in 10 minutes to a cooler that ignores them", n)
	}
	r.cooler.Deaf = false
	r.run(35 * time.Second)
	r.speed(2000)
}

func TestRefusedSpeedIsCounted(t *testing.T) {
	r := newRig(t)
	r.Connected()
	r.Frame(r.now, protocol.Reply{Code: protocol.SetRPM, Payload: []byte{2}})
	if n := r.Snapshot().Refused; n != 1 {
		t.Errorf("%d", n)
	}
}

func TestStuck(t *testing.T) {
	r := newRig(t)
	r.Connected()
	r.run(5 * time.Second)
	r.cooler.Jammed = true
	r.run(59 * time.Second)
	if r.Snapshot().Stuck {
		t.Error("stuck before a minute has passed")
	}
	r.run(3 * time.Second)
	if !r.Snapshot().Stuck {
		t.Error("not stuck after a minute")
	}
	r.cooler.Jammed = false
	r.run(time.Second)
	if r.Snapshot().Stuck {
		t.Error("still stuck while turning")
	}

	r.cooler.Jammed = true
	r.run(2 * time.Minute)
	r.cooler.LongPress()
	r.run(5 * time.Minute)
	if s := r.Snapshot(); s.Stuck || !s.Manual {
		t.Errorf("switched off by hand is not stuck: %+v", s)
	}
}

func TestRelease(t *testing.T) {
	r := newRig(t)
	if c, ok := r.Release(); ok {
		t.Errorf("not connected: %v", c)
	}
	r.Connected()
	if c, ok := r.Release(); ok {
		t.Errorf("never taken over: %v", c)
	}
	r.cooler.Realtime = true
	r.feed(r.cooler.Status())
	if _, ok := r.Release(); !ok {
		t.Error("left in the realtime mode a killed bs3d put it in")
	}
	r.run(5 * time.Second)
	if c, ok := r.Release(); !ok || c.Code() != protocol.ExitRealtime {
		t.Errorf("%v, %v", c, ok)
	}
	r.cooler.Click()
	r.run(time.Second)
	if c, ok := r.Release(); ok {
		t.Errorf("in the manual period: %v", c)
	}
}
