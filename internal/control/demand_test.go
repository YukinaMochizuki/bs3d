package control

import (
	"errors"
	"testing"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/config"
	"github.com/YukinaMochizuki/bs3d/internal/sensor"
)

var t0 = time.Unix(1_000_000, 0)

// A critical source, a plain one, and one that asks for no more than 2400.
func testConfig(t *testing.T) config.Config {
	t.Helper()
	c, err := config.Parse([]byte(`
smoothing: {rise: 0s, fall: 0s}
sources:
  - {name: board, kind: thermal_zone, zone: x, critical: true, curve: [{temp: 40, rpm: 1000}, {temp: 70, rpm: 4000}]}
  - {name: drive, kind: hwmon, chip: x, label: x, curve: [{temp: 50, rpm: 1000}, {temp: 80, rpm: 4000}]}
  - {name: cpu, kind: hwmon, chip: x, label: y, average: 60s, curve: [{temp: 70, rpm: 1000}, {temp: 90, rpm: 2400}]}
`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var broken = Reading{Err: errors.New("broken")}

func temps(board, drive, cpu float64) []Reading {
	return []Reading{{Temp: board}, {Temp: drive}, {Temp: cpu}}
}

func TestHighestDemandWins(t *testing.T) {
	d := NewDemand(testConfig(t))
	for i, tc := range []struct {
		in   []Reading
		want Want
	}{
		{temps(30, 30, 30), Want{1000, false}},
		{temps(50, 30, 30), Want{2000, false}},
		{temps(50, 65, 30), Want{2500, false}},
		{temps(70, 65, 30), Want{4000, true}},
		{temps(30, 90, 30), Want{4000, true}},
	} {
		if got := d.Update(t0.Add(time.Duration(i)*2*time.Second), tc.in); got != tc.want {
			t.Errorf("%d: %+v, want %+v", i, got, tc.want)
		}
	}
}

func TestCPUIsAveragedAndNeverHot(t *testing.T) {
	d := NewDemand(testConfig(t))
	now := t0
	step := func(cpu float64, n int) (w Want) {
		for range n {
			w = d.Update(now, temps(30, 30, cpu))
			now = now.Add(2 * time.Second)
		}
		return w
	}
	step(50, 30)
	if w := step(100, 3); w.RPM != 1000 {
		t.Errorf("a 6 s burst moved the fan to %d", w.RPM)
	}
	if w := step(100, 30); w != (Want{2400, false}) {
		t.Errorf("a minute at 100°C: %+v", w)
	}
}

func TestHysteresis(t *testing.T) {
	d := NewDemand(testConfig(t))
	now := t0
	for i, tc := range []struct {
		board float64
		want  int
	}{
		{50, 2000},
		{50.9, 2000},
		{51, 2100},
		{50.1, 2100},
		{50, 2000},
		{69.5, 3950},
		{70, 4000},
		{69.5, 4000}, // the top is reached although it is near
		{40.5, 1050},
		{40, 1000},
		{40.5, 1000}, // and so is the bottom
	} {
		now = now.Add(2 * time.Second)
		if got := d.Update(now, temps(tc.board, 30, 30)); got.RPM != tc.want {
			t.Errorf("%d: at %g: %d, want %d", i, tc.board, got.RPM, tc.want)
		}
	}
}

func TestFaults(t *testing.T) {
	ok, gone := Reading{Temp: 30}, Reading{Err: sensor.ErrAbsent}
	for name, tc := range map[string]struct {
		in   []Reading
		want Want
	}{
		"plain source":                    {[]Reading{ok, broken, ok}, Want{2400, false}},
		"critical source":                 {[]Reading{broken, ok, ok}, Want{3200, true}},
		"all":                             {[]Reading{broken, broken, broken}, Want{3200, true}},
		"absent is no fault":              {[]Reading{ok, gone, ok}, Want{1000, false}},
		"nothing left to read":            {[]Reading{gone, gone, gone}, Want{3200, true}},
		"a fault does not lower a demand": {[]Reading{{Temp: 65}, broken, ok}, Want{3500, false}},
	} {
		d := NewDemand(testConfig(t))
		if got := d.Update(t0, tc.in); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

// The floor applies even when it is closer to the current speed than the hysteresis.
func TestFaultFloorIgnoresHysteresis(t *testing.T) {
	d := NewDemand(testConfig(t))
	d.Update(t0, temps(53.5, 30, 30)) // 2350
	if got := d.Update(t0.Add(time.Minute), []Reading{{Temp: 53.5}, broken, {Temp: 30}}); got.RPM != 2400 {
		t.Errorf("%d", got.RPM)
	}
}

func TestOneFailedReadIsForgiven(t *testing.T) {
	d := NewDemand(testConfig(t))
	bad := []Reading{broken, {Temp: 30}, {Temp: 30}}
	d.Update(t0, temps(50, 30, 30))
	if got := d.Update(t0.Add(8*time.Second), bad); got.RPM != 2000 {
		t.Errorf("after 8 s: %d", got.RPM)
	}
	if got := d.Update(t0.Add(10*time.Second), bad); got.RPM != 3200 || d.Sources()[0].State != Unreadable {
		t.Errorf("after 10 s: %d, %+v", got.RPM, d.Sources()[0])
	}
	if got := d.Update(t0.Add(12*time.Second), temps(50, 30, 30)); got.RPM != 2000 || d.Sources()[0].State != Readable {
		t.Errorf("readable again: %d, %+v", got.RPM, d.Sources()[0])
	}
}

// A source that was asking for a lot when it was last seen keeps asking, until it is back or known to be gone.
func TestFailureDoesNotSlowTheFan(t *testing.T) {
	d := NewDemand(testConfig(t))
	d.Update(t0, temps(30, 80, 30))
	step := func(at time.Duration, drive Reading, want int) {
		t.Helper()
		// Not urgent: a broken sensor must not disable the button.
		if got := d.Update(t0.Add(at), []Reading{{Temp: 30}, drive, {Temp: 30}}); got != (Want{want, false}) {
			t.Errorf("after %s: %+v, want %d", at, got, want)
		}
	}
	step(time.Minute, broken, 4000)
	step(2*time.Minute, Reading{Err: sensor.ErrAbsent}, 1000)
	step(3*time.Minute, broken, 2400)
	step(4*time.Minute, Reading{Temp: 60}, 2000)
}

// However large the hysteresis, there is a speed after the first reading.
func TestFirstReadingCounts(t *testing.T) {
	cfg := testConfig(t)
	cfg.MinRPM, cfg.HysteresisRPM = 500, 1000
	cfg.Sources[0].Curve[0].RPM = 580
	cfg.Sources[1].Curve[0].RPM = 500
	cfg.Sources[2].Curve[0].RPM = 500
	if got := NewDemand(cfg).Update(t0, temps(30, 30, 30)); got.RPM != 580 {
		t.Errorf("%d", got.RPM)
	}
}
