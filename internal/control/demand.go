// Package control decides: which speed the temperatures ask for (Demand), and which commands bring the cooler
// there (Machine). Neither does any I/O or looks at a clock; both are told the time.
package control

import (
	"errors"
	"math"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
	"github.com/YukinaMochizuki/bs3d/internal/curve"
	"github.com/YukinaMochizuki/bs3d/internal/sensor"
)

// grace is how long a source that fails keeps its last speed before it counts as unreadable, so one failed
// read does not make the fan jump.
const grace = 10 * time.Second

// Reading is what one source gave: a temperature or an error.
type Reading struct {
	Temp float64
	Err  error
}

// State is how a source is doing.
type State int

// The states of a source.
const (
	Unknown State = iota // not read yet
	Readable
	Absent // not there, and that is fine
	Unreadable
)

// Source is a source as it was after the last Update.
type Source struct {
	Name     string
	State    State
	Err      error
	Temp     float64 // as read
	Smoothed float64 // as the curve sees it
	Demand   float64 // RPM; an unreadable source keeps its last one, 0 when it has no say
}

// Demand turns readings into the speed the fan should have.
type Demand struct {
	cfg     config.Config
	sources []*source
	rpm     int
}

type source struct {
	Source
	cfg      config.Source
	average  curve.Average
	smoother curve.Smoother
	lastGood time.Time
}

// NewDemand starts with no readings.
func NewDemand(cfg config.Config) *Demand {
	d := &Demand{cfg: cfg}
	for _, s := range cfg.Sources {
		d.sources = append(d.sources, &source{
			Source:   Source{Name: s.Name},
			cfg:      s,
			average:  curve.Average{Window: s.Average},
			smoother: curve.Smoother{Rise: cfg.Smoothing.Rise, Fall: cfg.Smoothing.Fall},
		})
	}
	return d
}

// Want is the speed to have, and whether it matters more than the button on the cooler: a temperature asks
// for all there is, or the temperatures that would say so cannot be read.
type Want struct {
	RPM    int
	Urgent bool
}

// Update takes one reading per source, in the configuration's order.
func (d *Demand) Update(now time.Time, readings []Reading) Want {
	var top, seen float64 // seen is the most a source asks for that can be read
	var floor, readable int
	urgent := false
	for i, s := range d.sources {
		s.update(now, readings[i])
		switch s.State {
		case Readable:
			readable++
			top, seen = max(top, s.Demand), max(seen, s.Demand)
		case Unreadable:
			floor = max(floor, d.cfg.Fault.AnyRPM)
			if s.cfg.Critical {
				floor, urgent = max(floor, d.cfg.Fault.CriticalRPM), true
			}
			// It may have been getting hotter when it was last seen, so it does not get to slow the fan down. It
			// does not overrule the button either: a broken sensor would disable it for good.
			top = max(top, s.Demand)
		}
	}
	if readable == 0 {
		floor, urgent = max(floor, d.cfg.Fault.CriticalRPM), true
	}

	asked := min(max(roundTo10(top), d.cfg.MinRPM), d.cfg.MaxRPM)
	// Small changes are ignored, except at the two ends, which would otherwise never quite be reached.
	if diff := asked - d.rpm; d.rpm == 0 || diff >= d.cfg.HysteresisRPM || -diff >= d.cfg.HysteresisRPM ||
		asked == d.cfg.MinRPM || asked == d.cfg.MaxRPM {
		d.rpm = asked
	}
	return Want{RPM: max(d.rpm, floor), Urgent: urgent || roundTo10(seen) >= d.cfg.MaxRPM}
}

func roundTo10(v float64) int { return int(math.Round(v/10)) * 10 }

func (s *source) update(now time.Time, r Reading) {
	s.Err = r.Err
	switch {
	case r.Err == nil:
		s.State, s.lastGood = Readable, now
		s.Temp = r.Temp
		v := r.Temp
		if s.cfg.Average > 0 {
			v = s.average.Add(now, v)
		}
		s.Smoothed = s.smoother.Add(now, v)
		s.Demand = s.cfg.Curve.At(s.Smoothed)
	case errors.Is(r.Err, sensor.ErrAbsent):
		s.forget(Absent)
		s.Demand = 0
	case s.State == Readable && now.Sub(s.lastGood) < grace && !s.lastGood.IsZero():
		// Keep the last speed for a moment.
	default:
		s.forget(Unreadable)
	}
}

func (s *source) forget(st State) {
	s.State, s.Temp, s.Smoothed = st, 0, 0
	s.average.Reset()
	s.smoother.Reset()
}

// Sources is every source's state.
func (d *Demand) Sources() []Source {
	out := make([]Source, len(d.sources))
	for i, s := range d.sources {
		out[i] = s.Source
	}
	return out
}
