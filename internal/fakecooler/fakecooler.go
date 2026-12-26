// Package fakecooler behaves like a BS3 PRO as far as bs3d can tell, for the tests.
package fakecooler

import (
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
)

// Cooler is the simulated device. Feed it reports with Receive and take a status with Status.
type Cooler struct {
	Asleep   bool
	Realtime bool
	Jammed   bool // the fan does not turn, whatever it is told
	Deaf     bool // commands are answered and have no effect
	Gear     int
	Supply   int

	realtimeRPM int
	sequence    uint16

	Got []protocol.Command // every command received
}

var gears = [5]int{0, 1700, 2400, 3000, 3700}

// New is a cooler that has just been switched on.
func New() *Cooler { return &Cooler{Gear: 2, Supply: 3} }

func (c *Cooler) target() int {
	switch {
	case c.Asleep:
		return 0
	case c.Realtime:
		return c.realtimeRPM
	}
	return gears[c.Gear]
}

// Receive handles a report from the host and returns the reply, or nil for one a real cooler would ignore.
func (c *Cooler) Receive(report []byte) []byte {
	cmd, ok := protocol.ParseCommand(report)
	if !ok {
		return nil
	}
	c.Got = append(c.Got, cmd)
	reply := protocol.Reply{Code: cmd.Code(), Payload: []byte{0x01}}
	if c.Deaf {
		return protocol.ReplyReport(reply)
	}
	switch cmd.Code() {
	case protocol.Wake:
		c.Asleep = false
	case protocol.EnterRealtime:
		if !c.Realtime {
			c.realtimeRPM = c.target()
		}
		c.Realtime = true
	case protocol.ExitRealtime:
		c.Realtime = false
	case protocol.SetRPM:
		if c.Realtime {
			c.realtimeRPM = cmd.RPM()
		} else {
			reply.Payload[0] = 0x02
		}
	}
	return protocol.ReplyReport(reply)
}

// Click is a short press of the button.
func (c *Cooler) Click() {
	switch {
	case c.Asleep:
		c.Asleep = false
	case c.Realtime:
		c.Realtime = false
	default:
		c.Gear = c.Gear%4 + 1
	}
}

// LongPress switches the cooler off; the link stays up.
func (c *Cooler) LongPress() { c.Asleep, c.Realtime = true, false }

// PowerCycle is what replugging the power does.
func (c *Cooler) PowerCycle() { c.Asleep, c.Realtime = false, false }

// Status is the next report the cooler pushes.
func (c *Cooler) Status() []byte {
	c.sequence++
	s := protocol.Status{
		Asleep: c.Asleep, Realtime: c.Realtime, Gear: c.Gear, Supply: c.Supply,
		RPM: c.target(), Target: c.target(), Sequence: c.sequence,
	}
	if c.Jammed {
		s.RPM = 0
	}
	return protocol.StatusReport(s)
}
