package control

import (
	"fmt"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/protocol"
)

const (
	// settle is how long the cooler needs between entering realtime mode and taking a speed.
	settle = 200 * time.Millisecond
	// firmly is how long after being told to the cooler must be in realtime mode to count as following bs3d.
	firmly = time.Second
	// A command that had no effect is sent again after firstRetry, then ever more slowly.
	firstRetry = 2 * time.Second
	maxRetry   = 30 * time.Second
	// stuckAfter is how long the fan may stand still against a target before it counts as stuck.
	stuckAfter = 60 * time.Second
)

// Machine holds what is known about the cooler and decides what to send it. The link's events (Connected,
// Disconnected, Frame) and the wanted speed (Want) go in; Next says which command to send, if any.
//
// What it believes is only what the cooler's status says, twice a second. A command is repeated until the
// status shows its effect.
//
// The button is noticed by its effect too. In realtime mode a click leaves that mode and a long press puts the
// cooler to sleep, and nothing else does either while the link stays up. So when one happens to a cooler that
// was following bs3d, someone pressed it, and bs3d leaves the cooler alone for a while. (A double click only
// changes the lights, and goes unnoticed.)
type Machine struct {
	manualFor time.Duration
	log       func(format string, args ...any)

	want      Want
	connected bool
	seen      bool // a status arrived on this connection
	status    protocol.Status

	following   bool // the cooler has been in realtime mode for us on this connection
	manualUntil time.Time

	sent    protocol.Command // the last command
	sentAt  time.Time
	retry   time.Duration
	entered time.Time // when realtime mode was last asked for

	stillSince time.Time
	stuck      bool

	refused int
}

// NewMachine starts disconnected.
func NewMachine(manualFor time.Duration, log func(format string, args ...any)) *Machine {
	return &Machine{manualFor: manualFor, log: log}
}

// Connected is called when the link is up. The cooler forgets realtime mode when the link goes, so everything
// starts over, a manual period included.
func (m *Machine) Connected() {
	*m = Machine{manualFor: m.manualFor, log: m.log, want: m.want, refused: m.refused, connected: true}
}

// Disconnected is called when the link is gone.
func (m *Machine) Disconnected() {
	m.Connected()
	m.connected = false
}

// SetWant takes the speed the temperatures ask for.
func (m *Machine) SetWant(w Want) { m.want = w }

// Frame takes what the cooler sent.
func (m *Machine) Frame(now time.Time, f protocol.Frame) {
	switch f := f.(type) {
	case protocol.Reply:
		if f.Refused() {
			m.refused++
		}
	case protocol.Status:
		m.takeStatus(now, f)
	}
}

func (m *Machine) takeStatus(now time.Time, s protocol.Status) {
	before, first := m.status, !m.seen
	m.status, m.seen = s, true
	if first || before.Supply != s.Supply {
		m.logSupply()
	}

	switch {
	case s.Realtime && !s.Asleep:
		// A cooler found in realtime mode may be on its way out of it, told so by the bs3d that ran before
		// this one. Only one that is there some time after being told by us is following us.
		if !m.manual() && !m.entered.IsZero() && now.Sub(m.entered) >= firmly {
			m.following = true
		}
	case m.following:
		m.following = false
		m.manualUntil = now.Add(m.manualFor)
		what := fmt.Sprintf("gear %d", s.Gear)
		if s.Asleep {
			what = "off"
		}
		m.log("the button was pressed (%s): manual for %s", what, m.manualFor)
	}

	if s.Asleep || m.manual() || s.Target == 0 || s.RPM > 0 {
		if m.stuck {
			m.log("the fan is no longer stuck")
		}
		m.stillSince, m.stuck = time.Time{}, false
		return
	}
	if m.stillSince.IsZero() {
		m.stillSince = now
	}
	if !m.stuck && now.Sub(m.stillSince) >= stuckAfter {
		m.stuck = true
		m.log("the fan has not turned for %s although it should run at %d RPM", stuckAfter, s.Target)
	}
}

func (m *Machine) logSupply() {
	if m.status.Supply == 1 || m.status.Supply == 2 {
		m.log("the cooler's power supply is too weak for full speed (level %d of 3)", m.status.Supply)
	}
}

func (m *Machine) manual() bool { return !m.manualUntil.IsZero() }

// Next is the command to send now, if there is one.
func (m *Machine) Next(now time.Time) (protocol.Command, bool) {
	if !m.connected || !m.seen || m.want.RPM == 0 {
		return protocol.Command{}, false
	}
	if m.manual() {
		switch {
		case m.want.Urgent:
			m.log("too hot, or blind: taking control back from the button")
		case !now.Before(m.manualUntil):
			m.log("the manual period is over")
		default:
			return protocol.Command{}, false
		}
		m.manualUntil = time.Time{}
	}

	var c protocol.Command
	switch {
	case m.status.Asleep:
		c = protocol.Simple(protocol.Wake)
	case !m.status.Realtime || m.entered.IsZero():
		c = protocol.Simple(protocol.EnterRealtime)
	case m.status.Target != m.want.RPM:
		if now.Sub(m.entered) < settle {
			return protocol.Command{}, false
		}
		var err error
		if c, err = protocol.Speed(m.want.RPM); err != nil {
			m.log("%v", err)
			return protocol.Command{}, false
		}
	default:
		m.sent = protocol.Command{}
		return protocol.Command{}, false
	}

	if c == m.sent {
		if now.Sub(m.sentAt) < m.retry {
			return protocol.Command{}, false
		}
		m.retry = min(2*m.retry, maxRetry)
		m.log("no effect yet: sending %v again", c)
	} else {
		m.retry = firstRetry
	}
	m.sent, m.sentAt = c, now
	if c.Code() == protocol.EnterRealtime {
		m.entered = now
	}
	return c, true
}

// Release is the command that hands the cooler back to its own gears when bs3d stops, if it took it from them, or
// the bs3d before this one did.
func (m *Machine) Release() (protocol.Command, bool) {
	if !m.connected || m.manual() || m.entered.IsZero() && !m.status.Realtime {
		return protocol.Command{}, false
	}
	return protocol.Simple(protocol.ExitRealtime), true
}

// Snapshot is what the metrics show.
type Snapshot struct {
	Want      Want
	Connected bool
	Seen      bool
	Status    protocol.Status
	Manual    bool
	Stuck     bool
	Refused   int
}

// Snapshot is the current state.
func (m *Machine) Snapshot() Snapshot {
	return Snapshot{
		Want: m.want, Connected: m.connected, Seen: m.seen, Status: m.status,
		Manual: m.manual(), Stuck: m.stuck, Refused: m.refused,
	}
}
