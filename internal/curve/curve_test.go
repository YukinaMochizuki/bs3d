package curve

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Unix(1_000_000, 0)

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestAt(t *testing.T) {
	c := Curve{{40, 1000}, {50, 2000}, {60, 4000}}
	for temp, want := range map[float64]float64{-5: 1000, 40: 1000, 45: 1500, 50: 2000, 55: 3000, 60: 4000, 99: 4000} {
		if got := c.At(temp); !near(got, want) {
			t.Errorf("At(%g) = %g, want %g", temp, got, want)
		}
	}
	if got := (Curve{{0, 1700}}).At(80); got != 1700 {
		t.Errorf("one point is a fixed speed, got %g", got)
	}
}

func TestValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		c  Curve
		ok bool
	}{
		"good":           {Curve{{40, 1000}, {50, 1000}, {60, 4000}}, true},
		"one point":      {Curve{{40, 1000}}, true},
		"empty":          {nil, false},
		"same temp":      {Curve{{40, 1000}, {40, 2000}}, false},
		"temps backward": {Curve{{50, 1000}, {40, 2000}}, false},
		"slows down":     {Curve{{40, 2000}, {50, 1000}}, false},
		"too fast":       {Curve{{40, 1000}, {50, 4100}}, false},
		"too slow":       {Curve{{40, 300}}, false},
		"NaN":            {Curve{{math.NaN(), 1000}}, false},
	} {
		if err := tc.c.Validate(1000, 4000); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSmoother(t *testing.T) {
	s := Smoother{Rise: 10 * time.Second, Fall: 60 * time.Second}
	if got := s.Add(t0, 40); got != 40 {
		t.Errorf("first reading: %g", got)
	}
	// One time constant up covers 63% of the step, whatever the number of readings.
	var got float64
	for i := 1; i <= 5; i++ {
		got = s.Add(t0.Add(time.Duration(i)*2*time.Second), 50)
	}
	if want := 40 + 10*(1-math.Exp(-1)); !near(got, want) {
		t.Errorf("rising: %g, want %g", got, want)
	}
	from := got
	got = s.Add(t0.Add(70*time.Second), 0)
	if want := from * math.Exp(-1); !near(got, want) {
		t.Errorf("falling: %g, want %g", got, want)
	}
	s.Reset()
	if got := s.Add(t0.Add(71*time.Second), 80); got != 80 {
		t.Errorf("after a reset: %g", got)
	}
}

func TestAverage(t *testing.T) {
	a := Average{Window: 60 * time.Second}
	var got float64
	for i := range 60 { // two minutes: one at 60, one at 100
		v := 60.0
		if i >= 30 {
			v = 100
		}
		got = a.Add(t0.Add(time.Duration(i)*2*time.Second), v)
		if i == 44 && !near(got, 80) {
			t.Errorf("half way through the window: %g, want 80", got)
		}
	}
	if got != 100 {
		t.Errorf("the old minute is still counted: %g", got)
	}
	if len(a.samples) != 30 {
		t.Errorf("%d samples kept", len(a.samples))
	}
}
