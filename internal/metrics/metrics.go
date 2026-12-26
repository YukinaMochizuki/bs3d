// Package metrics shows bs3d's state to Prometheus.
package metrics

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/control"
)

// State is everything the metrics are made of.
type State struct {
	Version  string
	Config   string // its hash
	Control  control.Snapshot
	Sources  []control.Source
	Connects int
}

// Exporter holds the latest State and serves it.
type Exporter struct {
	mu    sync.Mutex
	state State
}

// Set replaces the state.
func (e *Exporter) Set(s State) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.state = s
}

func (e *Exporter) get() State {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state
}

// ServeHTTP answers /metrics.
func (e *Exporter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/metrics" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	Write(w, e.get())
}

const rebind = 30 * time.Second

// Serve listens until ctx ends. An address that cannot be bound, like one of a network that is not up yet, is
// tried again and again: the fan does not depend on it.
func (e *Exporter) Serve(ctx context.Context, addr string, log func(format string, args ...any)) {
	for said := false; ctx.Err() == nil; {
		l, err := new(net.ListenConfig).Listen(ctx, "tcp", addr)
		if err == nil {
			log("metrics on http://%s/metrics", l.Addr())
			said = false
			srv := &http.Server{Handler: e, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second}
			stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
			err = srv.Serve(l)
			stop()
		}
		if ctx.Err() == nil && !said {
			log("no metrics for now, still trying: %v", err)
			said = true
		}
		select {
		case <-ctx.Done():
		case <-time.After(rebind):
		}
	}
}

// Write renders a state in the Prometheus text format. What is not known is left out, never shown as 0.
func Write(w io.Writer, s State) {
	family := func(name, kind, help string) { fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind) }
	gauge := func(name, help string, v int) {
		family(name, "gauge", help)
		fmt.Fprintf(w, "%s %d\n", name, v)
	}
	c := s.Control

	family("bs3d_build_info", "gauge", "The running version.")
	fmt.Fprintf(w, "bs3d_build_info{version=%q} 1\n", s.Version)
	family("bs3d_config_info", "gauge", "The running configuration: the first 12 digits of the file's SHA-256.")
	fmt.Fprintf(w, "bs3d_config_info{sha256=%q} 1\n", s.Config)
	gauge("bs3d_connected", "Whether the cooler is connected and reporting.", b(c.Connected && c.Seen))
	family("bs3d_connects_total", "counter", "Connections made to the cooler.")
	fmt.Fprintf(w, "bs3d_connects_total %d\n", s.Connects)
	family("bs3d_speed_refused_total", "counter", "Speeds the cooler did not take.")
	fmt.Fprintf(w, "bs3d_speed_refused_total %d\n", c.Refused)
	gauge("bs3d_manual", "Whether the button on the cooler is being respected instead of the curves.", b(c.Manual))
	gauge("bs3d_fan_stuck", "Whether the fan stands still although it should turn.", b(c.Stuck))
	if c.Want.RPM > 0 {
		gauge("bs3d_wanted_rpm", "The speed the temperatures ask for.", c.Want.RPM)
	}
	if c.Connected && c.Seen {
		gauge("bs3d_fan_rpm", "The fan's measured speed.", c.Status.RPM)
		gauge("bs3d_fan_target_rpm", "The speed the cooler says it is trying to hold.", c.Status.Target)
		gauge("bs3d_asleep", "Whether the cooler is switched off.", b(c.Status.Asleep))
		gauge("bs3d_realtime", "Whether the cooler follows bs3d rather than one of its own gears.", b(c.Status.Realtime))
		gauge("bs3d_supply_level", "The cooler's power supply: 3 allows full speed, 0 is not known yet.", c.Status.Supply)
	}

	per := func(name, help string, show func(control.Source) bool, v func(control.Source) float64) {
		family(name, "gauge", help)
		for _, src := range s.Sources {
			if show(src) {
				fmt.Fprintf(w, "%s{source=%q} %g\n", name, src.Name, v(src))
			}
		}
	}
	present := func(src control.Source) bool {
		return src.State == control.Readable || src.State == control.Unreadable
	}
	readable := func(src control.Source) bool { return src.State == control.Readable }
	per("bs3d_source_readable", "Whether a temperature can be read. Left out for a source that is absent on purpose.",
		present, func(src control.Source) float64 { return float64(b(readable(src))) })
	per("bs3d_source_celsius", "A temperature as read.", readable, func(src control.Source) float64 { return src.Temp })
	per("bs3d_source_smoothed_celsius", "A temperature as its curve sees it.",
		readable, func(src control.Source) float64 { return src.Smoothed })
	per("bs3d_source_demand_rpm", "The speed a source's curve asks for.",
		readable, func(src control.Source) float64 { return src.Demand })
}

func b(v bool) int {
	if v {
		return 1
	}
	return 0
}
