// Package config reads bs3d's configuration file.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/YukinaMochizuki/bs3d/internal/curve"
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
)

// Config is the whole file. A field left out keeps its default.
type Config struct {
	// Listen is the address of the metrics endpoint; empty for none.
	Listen string `yaml:"listen"`
	// Interval is how often the temperatures are read.
	Interval time.Duration `yaml:"interval"`
	// ManualFor is how long a press of the cooler's button is respected.
	ManualFor time.Duration `yaml:"manual_for"`
	// MinRPM and MaxRPM bound every speed bs3d asks for. A curve that reaches MaxRPM is what "too hot" means.
	MinRPM int `yaml:"min_rpm"`
	MaxRPM int `yaml:"max_rpm"`
	// HysteresisRPM is the smallest change worth sending.
	HysteresisRPM int       `yaml:"hysteresis_rpm"`
	Smoothing     Smoothing `yaml:"smoothing"`
	Fault         Fault     `yaml:"fault"`
	Sources       []Source  `yaml:"sources"`

	// Hash is the start of the file's SHA-256, to tell which version is running.
	Hash string `yaml:"-"`
}

// Smoothing holds the time constants temperatures are followed with.
type Smoothing struct {
	Rise time.Duration `yaml:"rise"`
	Fall time.Duration `yaml:"fall"`
}

// Fault holds the speeds that apply when bs3d cannot see.
type Fault struct {
	// AnyRPM is the least speed while a source cannot be read.
	AnyRPM int `yaml:"any_rpm"`
	// CriticalRPM is the least speed while a critical source, or every source, cannot be read.
	CriticalRPM int `yaml:"critical_rpm"`
}

// The kinds of source.
const (
	KindThermalZone = "thermal_zone"
	KindHwmon       = "hwmon"
	KindNvidia      = "nvidia"
)

// Source is one temperature and the curve that follows it.
type Source struct {
	Name string `yaml:"name"`
	Kind string `yaml:"kind"`
	// Zone is the type of a thermal_zone, as /sys/class/thermal/*/type has it.
	Zone string `yaml:"zone"`
	// Chip and Label name a hwmon sensor, as its name and temp*_label files have them. The hottest of all
	// that match counts.
	Chip  string `yaml:"chip"`
	Label string `yaml:"label"`
	// Critical makes losing this source as serious as losing all of them.
	Critical bool `yaml:"critical"`
	// Average is a window to take the mean of, before smoothing.
	Average time.Duration `yaml:"average"`
	Curve   curve.Curve   `yaml:"curve"`
}

func defaults() Config {
	return Config{
		Interval:      2 * time.Second,
		ManualFor:     2 * time.Hour,
		MinRPM:        1000,
		MaxRPM:        protocol.MaxRPM,
		HysteresisRPM: 100,
		Smoothing:     Smoothing{Rise: 10 * time.Second, Fall: 60 * time.Second},
		Fault:         Fault{AnyRPM: 2400, CriticalRPM: 3200},
	}
}

// Load reads and checks a file.
func Load(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c, err := Parse(b)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse checks the text of a file. A key it does not know is an error, so a typo cannot quietly leave a
// default in place.
func Parse(b []byte) (Config, error) {
	c := defaults()
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("more than one YAML document")
	}
	sum := sha256.Sum256(b)
	c.Hash = hex.EncodeToString(sum[:6])
	return c, c.validate()
}

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func (c Config) validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.Listen != "" {
		if _, _, err := net.SplitHostPort(c.Listen); err != nil {
			bad("listen: %w", err)
		}
	}
	if c.Interval < time.Second || c.Interval > 10*time.Second {
		bad("interval: %s is outside 1s-10s", c.Interval)
	}
	if c.ManualFor < 0 {
		bad("manual_for: %s is negative", c.ManualFor)
	}
	if c.MinRPM < protocol.MinRPM || c.MaxRPM > protocol.MaxRPM || c.MinRPM > c.MaxRPM {
		bad("min_rpm, max_rpm: %d-%d is not a range within %d-%d", c.MinRPM, c.MaxRPM, protocol.MinRPM, protocol.MaxRPM)
	}
	if c.HysteresisRPM < 0 || c.HysteresisRPM > 1000 {
		bad("hysteresis_rpm: %d is outside 0-1000", c.HysteresisRPM)
	}
	if c.Smoothing.Rise < 0 || c.Smoothing.Rise > time.Minute || c.Smoothing.Fall < 0 || c.Smoothing.Fall > 10*time.Minute {
		bad("smoothing: rise must be 0-1m and fall 0-10m")
	}
	if c.Fault.AnyRPM < c.MinRPM || c.Fault.CriticalRPM < c.Fault.AnyRPM || c.Fault.CriticalRPM > c.MaxRPM {
		bad("fault: needs min_rpm <= any_rpm <= critical_rpm <= max_rpm")
	}
	if len(c.Sources) == 0 {
		bad("sources: at least one is needed")
	}
	seen := map[string]bool{}
	for i, s := range c.Sources {
		if !nameRE.MatchString(s.Name) {
			bad("sources[%d]: name %q must be lower-case letters, digits and _", i, s.Name)
		}
		if seen[s.Name] {
			bad("sources[%d]: a second source called %q", i, s.Name)
		}
		seen[s.Name] = true
		if err := s.validate(c.MinRPM, c.MaxRPM); err != nil {
			bad("source %s: %w", s.Name, err)
		}
	}
	return errors.Join(errs...)
}

func (s Source) validate(minRPM, maxRPM int) error {
	hwmon := s.Chip != "" || s.Label != ""
	switch s.Kind {
	case KindThermalZone:
		if s.Zone == "" || hwmon {
			return errors.New("a thermal_zone takes zone, and not chip or label")
		}
	case KindHwmon:
		if s.Chip == "" || s.Label == "" || s.Zone != "" {
			return errors.New("a hwmon source takes chip and label, and not zone")
		}
	case KindNvidia:
		if s.Zone != "" || hwmon {
			return errors.New("an nvidia source takes no zone, chip or label")
		}
	default:
		return fmt.Errorf("kind %q is not %s, %s or %s", s.Kind, KindThermalZone, KindHwmon, KindNvidia)
	}
	if s.Average < 0 || s.Average > 10*time.Minute {
		return fmt.Errorf("average: %s is outside 0-10m", s.Average)
	}
	return s.Curve.Validate(minRPM, maxRPM)
}
