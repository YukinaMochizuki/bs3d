// Package curve turns temperatures into fan speeds.
package curve

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Point is one corner of a curve.
type Point struct {
	Temp float64 `yaml:"temp"`
	RPM  int     `yaml:"rpm"`
}

// Curve is a fan speed per temperature: straight lines between its points, level before the first and after
// the last.
type Curve []Point

// Validate checks that a curve rises, and stays between two speeds.
func (c Curve) Validate(minRPM, maxRPM int) error {
	if len(c) == 0 {
		return errors.New("a curve needs at least one point")
	}
	for i, p := range c {
		if math.IsNaN(p.Temp) || math.IsInf(p.Temp, 0) {
			return fmt.Errorf("point %d: temp is not a number", i+1)
		}
		if p.RPM < minRPM || p.RPM > maxRPM {
			return fmt.Errorf("point %d: %d RPM is outside %d-%d", i+1, p.RPM, minRPM, maxRPM)
		}
		if i == 0 {
			continue
		}
		if p.Temp <= c[i-1].Temp {
			return fmt.Errorf("point %d: %g°C does not come after %g°C", i+1, p.Temp, c[i-1].Temp)
		}
		if p.RPM < c[i-1].RPM {
			return fmt.Errorf("point %d: the fan would slow down from %d to %d RPM as it gets hotter", i+1, c[i-1].RPM, p.RPM)
		}
	}
	return nil
}

// At is the speed the curve asks for at a temperature.
func (c Curve) At(temp float64) float64 {
	if temp <= c[0].Temp {
		return float64(c[0].RPM)
	}
	for i := 1; i < len(c); i++ {
		lo, hi := c[i-1], c[i]
		if temp < hi.Temp {
			return float64(lo.RPM) + (temp-lo.Temp)/(hi.Temp-lo.Temp)*float64(hi.RPM-lo.RPM)
		}
	}
	return float64(c[len(c)-1].RPM)
}

// Smoother follows a temperature with a lag, quicker on the way up than on the way down. Rise and Fall are
// time constants: after one of them, 63% of a step has been followed.
type Smoother struct {
	Rise, Fall time.Duration

	value float64
	at    time.Time
	set   bool
}

// Add takes a reading and returns the smoothed value. The first reading is taken as it is, so a machine
// that is already hot is not treated as cold.
func (s *Smoother) Add(now time.Time, v float64) float64 {
	if !s.set {
		s.value, s.at, s.set = v, now, true
		return v
	}
	tau := s.Rise
	if v < s.value {
		tau = s.Fall
	}
	dt := now.Sub(s.at)
	s.at = now
	if tau <= 0 {
		s.value = v
	} else if dt > 0 {
		s.value += (v - s.value) * (1 - math.Exp(-dt.Seconds()/tau.Seconds()))
	}
	return s.value
}

// Reset forgets everything.
func (s *Smoother) Reset() { s.set = false }

// Average is the mean of the readings of a time window, for a sensor that jumps faster than a fan should.
type Average struct {
	Window time.Duration

	samples []sample
}

type sample struct {
	at time.Time
	v  float64
}

// Add takes a reading and returns the mean of the window that ends with it.
func (a *Average) Add(now time.Time, v float64) float64 {
	a.samples = append(a.samples, sample{now, v})
	for now.Sub(a.samples[0].at) >= a.Window && len(a.samples) > 1 {
		a.samples = a.samples[1:]
	}
	var sum float64
	for _, s := range a.samples {
		sum += s.v
	}
	return sum / float64(len(a.samples))
}

// Reset forgets everything.
func (a *Average) Reset() { a.samples = nil }
