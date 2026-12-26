package config

import (
	"strings"
	"testing"
	"time"
)

func TestExampleIsGoodAndShowsTheDefaults(t *testing.T) {
	c, err := Load("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d := defaults()
	d.Listen, d.Sources = c.Listen, c.Sources
	if c.Interval != d.Interval || c.ManualFor != d.ManualFor || c.MinRPM != d.MinRPM || c.MaxRPM != d.MaxRPM ||
		c.HysteresisRPM != d.HysteresisRPM || c.Smoothing != d.Smoothing || c.Fault != d.Fault {
		t.Errorf("the example shows %+v, the defaults are %+v", c, d)
	}
	if len(c.Sources) != 4 || c.Sources[3].Average != time.Minute || !c.Sources[0].Critical {
		t.Errorf("sources: %+v", c.Sources)
	}
}

const good = `
sources:
  - {name: board, kind: thermal_zone, zone: acpitz, curve: [{temp: 40, rpm: 1000}]}
`

func TestDefaults(t *testing.T) {
	c, err := Parse([]byte(good))
	if err != nil || c.Listen != "" || c.ManualFor != 2*time.Hour || c.Fault.CriticalRPM != 3200 {
		t.Errorf("%+v, %v", c, err)
	}
}

func TestRefused(t *testing.T) {
	source := func(s string) string { return "sources: [" + s + "]" }
	for name, tc := range map[string]struct{ in, want string }{
		"empty":              {"", "at least one"},
		"typo":               {"hysteresis: 5" + good, "hysteresis"},
		"typo in a source":   {source("{name: a, kind: nvidia, curves: []}"), "curves"},
		"two documents":      {good + "---\n" + good, "more than one"},
		"listen":             {"listen: nowhere" + good, "listen"},
		"interval":           {"interval: 1ms" + good, "interval"},
		"manual":             {"manual_for: -1s" + good, "manual_for"},
		"below the cooler":   {"min_rpm: 100" + good, "min_rpm"},
		"above the cooler":   {"max_rpm: 5000" + good, "max_rpm"},
		"hysteresis":         {"hysteresis_rpm: -1" + good, "hysteresis"},
		"smoothing":          {"smoothing: {rise: 1h}" + good, "smoothing"},
		"fault order":        {"fault: {any_rpm: 3300}" + good, "fault"},
		"fault above max":    {"fault: {critical_rpm: 4500}" + good, "fault"},
		"no name":            {source("{kind: nvidia, curve: [{temp: 1, rpm: 1000}]}"), "name"},
		"twice":              {source("{name: a, kind: nvidia, curve: [{temp: 1, rpm: 1000}]}, {name: a, kind: nvidia, curve: [{temp: 1, rpm: 1000}]}"), "second"},
		"kind":               {source("{name: a, kind: x, curve: [{temp: 1, rpm: 1000}]}"), "kind"},
		"zone missing":       {source("{name: a, kind: thermal_zone, curve: [{temp: 1, rpm: 1000}]}"), "zone"},
		"label missing":      {source("{name: a, kind: hwmon, chip: nvme, curve: [{temp: 1, rpm: 1000}]}"), "label"},
		"nvidia with a zone": {source("{name: a, kind: nvidia, zone: z, curve: [{temp: 1, rpm: 1000}]}"), "nvidia"},
		"average":            {source("{name: a, kind: nvidia, average: 1h, curve: [{temp: 1, rpm: 1000}]}"), "average"},
		"no curve":           {source("{name: a, kind: nvidia}"), "point"},
		"curve below min":    {source("{name: a, kind: nvidia, curve: [{temp: 1, rpm: 900}]}"), "outside"},
	} {
		if _, err := Parse([]byte(tc.in)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want one about %q", name, err, tc.want)
		}
	}
}
