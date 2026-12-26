package protocol

import (
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Every byte value, as a command: only the allowlist encodes. This is what keeps the commands that erase
// firmware or settings from ever leaving this program.
func TestOnlyAllowlistedCommandsEncode(t *testing.T) {
	want := map[Code]bool{0x05: true, 0x21: true, 0x23: true, 0x24: true}
	for v := range 256 {
		c := Command{code: Code(v), rpm: 2000}
		b, err := c.Encode()
		if want[Code(v)] != (err == nil) {
			t.Errorf("0x%02X: err = %v, allowed should be %v", v, err, want[Code(v)])
		}
		if err != nil && b != nil {
			t.Errorf("0x%02X: refused but returned bytes", v)
		}
		if err == nil && (len(b) != ReportLen || b[3] != byte(v)) {
			t.Errorf("0x%02X: encoded as % x", v, b)
		}
	}
}

func TestEncode(t *testing.T) {
	speed, err := Speed(2600)
	if err != nil {
		t.Fatal(err)
	}
	for want, c := range map[string]Command{
		"02 5a a5 23 02 25":       Simple(EnterRealtime),
		"02 5a a5 24 02 26":       Simple(ExitRealtime),
		"02 5a a5 05 02 07":       Simple(Wake),
		"02 5a a5 21 04 28 0a 57": speed,
	} {
		full := append(unhex(t, want), make([]byte, ReportLen)...)[:ReportLen]
		if got, err := c.Encode(); err != nil || !reflect.DeepEqual(got, full) {
			t.Errorf("%v: got % x, %v; want % x", c, got, err, full)
		}
	}
}

func TestSpeedRange(t *testing.T) {
	for rpm, ok := range map[int]bool{-1: false, 0: false, 499: false, 500: true, 4000: true, 4001: false, 66036: false} {
		if _, err := Speed(rpm); (err == nil) != ok {
			t.Errorf("Speed(%d): err = %v", rpm, err)
		}
	}
	if _, err := Simple(SetRPM).Encode(); err == nil {
		t.Error("a speed command without a speed was encoded")
	}
}

// Frames captured from a BS3 PRO on firmware 0.0.2.4, but where a comment says otherwise.
func TestDecodeRealFrames(t *testing.T) {
	for in, want := range map[string]Frame{
		"01 5a a5 ef 0d 6a 02 05 60 09 60 09 01 00 73 09 bc": Status{Gear: 2, Supply: 3, RPM: 2400, Target: 2400, Sequence: 0x0973},
		"01 5a a5 01 06 00 00 02 04 0d":                      Reply{Code: 0x01, Payload: []byte{0, 0, 2, 4}},
		"01 5a a5 07 03 03 0d":                               Reply{Code: 0x07, Payload: []byte{3}},
		"01 5a a5 27 0a a4 06 60 09 b8 0b 74 0e 89":          Reply{Code: 0x27, Payload: []byte{0xa4, 6, 0x60, 9, 0xb8, 0xb, 0x74, 0xe}},
		// Published by flydigictl: a BS3 PRO in realtime mode.
		"01 5a a5 ef 0d 68 03 05 6c 07 6c 07 01 01 b4 23 2b": Status{Realtime: true, Gear: 1, Supply: 3, RPM: 1900, Target: 1900, Sequence: 0x23b4},
		// The first frame with the asleep bit set by hand, as flydigictl documents it.
		"01 5a a5 ef 0d 6b 02 05 60 09 60 09 01 00 73 09 bd": Status{Asleep: true, Gear: 2, Supply: 3, RPM: 2400, Target: 2400, Sequence: 0x0973},
	} {
		for _, pad := range []int{0, 8} { // as captured, and padded the way a report is
			got, err := Decode(append(unhex(t, in), make([]byte, pad)...))
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: got %+v, %v; want %+v", in, got, err, want)
			}
		}
	}
}

func TestDecodeFlags(t *testing.T) {
	got, err := Decode(StatusReport(Status{Asleep: true, Realtime: true, Gear: 4, Supply: 1, Target: 1000}))
	if want := (Status{Asleep: true, Realtime: true, Gear: 4, Supply: 1, Target: 1000}); err != nil || got != want {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestDecodeRefusesGarbage(t *testing.T) {
	for _, in := range []string{
		"", "01", "01 5a a5 ef 0d",
		"02 5a a5 07 03 03 0d",       // the host's report id
		"01 5a a5 07 03 03 0e",       // checksum
		"01 5a a5 07 ff 03 0d",       // length past the end
		"01 5a a5 07 00 07 0d",       // length below its own two bytes
		"01 5a a5 ef 03 00 f2 00 00", // a status too short to be one
	} {
		if f, err := Decode(unhex(t, in)); err == nil {
			t.Errorf("%q decoded as %+v", in, f)
		}
	}
}

func TestRefused(t *testing.T) {
	for _, tc := range []struct {
		r    Reply
		want bool
	}{
		{Reply{SetRPM, []byte{1}}, false},
		{Reply{SetRPM, []byte{2}}, true},
		{Reply{SetRPM, nil}, true},
		{Reply{EnterRealtime, []byte{2}}, false},
	} {
		if tc.r.Refused() != tc.want {
			t.Errorf("%+v: refused = %v", tc.r, !tc.want)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte{1, 0x5a, 0xa5, 7, 3, 3, 0xd})
	f.Fuzz(func(_ *testing.T, b []byte) { _, _ = Decode(b) })
}
