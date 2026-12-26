// Package protocol is the part of the Flydigi BS3 PRO's HID protocol that bs3d uses: building the few
// reports it may send, and decoding what the cooler sends back.
//
// A frame is `5A A5 <cmd> <len> <payload> <checksum>`, where len is the payload's length plus 2, and the
// checksum is the low byte of the sum of cmd, len and payload. Over Bluetooth a frame travels in a 25-byte
// HID report: id 0x02 for what the host sends, 0x01 for what the cooler sends.
//
// The knowledge comes from flydigictl (https://github.com/ElXreno/flydigictl, MIT, see NOTICE).
package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// ReportLen is the length of every report the host sends.
const ReportLen = 25

const (
	reportIn  = 0x01
	reportOut = 0x02
)

var magic = []byte{0x5A, 0xA5}

// Code is a command byte.
type Code byte

// The only commands bs3d sends. The cooler knows others, and three of them destroy something: 0xDF erases
// its firmware, 0x06 wipes its settings, and 0x08 with a bad value corrupts its gear table. So a Command
// can only be made by the constructors below, and Encode refuses any other code on top of that.
const (
	Wake          Code = 0x05
	SetRPM        Code = 0x21
	EnterRealtime Code = 0x23
	ExitRealtime  Code = 0x24
)

// status is the frame the cooler pushes by itself, twice a second.
const status Code = 0xEF

// The speeds the cooler can hold. Below MinRPM the fan stalls.
const (
	MinRPM = 500
	MaxRPM = 4000
)

func allowed(c Code) bool {
	switch c {
	case Wake, SetRPM, EnterRealtime, ExitRealtime:
		return true
	}
	return false
}

// Command is one report to send.
type Command struct {
	code Code
	rpm  uint16 // SetRPM only
}

// Simple is a command without a payload. Its code is checked by Encode.
func Simple(c Code) Command { return Command{code: c} }

// Speed asks the cooler to hold a speed. It is honoured only in realtime mode.
func Speed(rpm int) (Command, error) {
	if rpm < MinRPM || rpm > MaxRPM {
		return Command{}, fmt.Errorf("speed %d RPM is outside %d-%d", rpm, MinRPM, MaxRPM)
	}
	return Command{code: SetRPM, rpm: uint16(rpm)}, nil
}

// Code is the command's code.
func (c Command) Code() Code { return c.code }

// RPM is the speed a SetRPM command asks for.
func (c Command) RPM() int { return int(c.rpm) }

func (c Command) String() string {
	if c.code == SetRPM {
		return fmt.Sprintf("set %d RPM", c.rpm)
	}
	return fmt.Sprintf("command 0x%02X", byte(c.code))
}

// Encode is the only way from a Command to bytes for the cooler.
func (c Command) Encode() ([]byte, error) {
	if !allowed(c.code) {
		return nil, fmt.Errorf("refusing to send command 0x%02X: not on the allowlist", byte(c.code))
	}
	var payload []byte
	if c.code == SetRPM {
		if c.rpm < MinRPM || c.rpm > MaxRPM {
			return nil, fmt.Errorf("refusing to send %d RPM", c.rpm)
		}
		payload = binary.LittleEndian.AppendUint16(nil, c.rpm)
	}
	return build(reportOut, c.code, payload), nil
}

func build(id byte, code Code, payload []byte) []byte {
	report := make([]byte, 0, ReportLen)
	report = append(report, id, magic[0], magic[1], byte(code), byte(2+len(payload)))
	report = append(report, payload...)
	report = append(report, checksum(report[3:]))
	return report[:ReportLen]
}

func checksum(b []byte) byte {
	var sum byte
	for _, v := range b {
		sum += v
	}
	return sum
}

// Frame is a decoded report from the cooler: a Status, or the Reply to a command.
type Frame interface{ frame() }

// Status is what the cooler reports about itself every 500 ms.
type Status struct {
	Asleep   bool
	Realtime bool // following the host's speed rather than one of its gears
	Gear     int  // 1-4
	Supply   int  // 0 undecided, 1-3; only 3 allows the full speed
	RPM      int  // measured
	Target   int  // what the cooler is trying to hold
	Sequence uint16
}

// Reply answers a command.
type Reply struct {
	Code    Code
	Payload []byte
}

func (Status) frame() {}
func (Reply) frame()  {}

// Refused reports whether this is the cooler saying it did not take a speed, which it does when it is not in
// realtime mode.
func (r Reply) Refused() bool {
	return r.Code == SetRPM && (len(r.Payload) == 0 || r.Payload[0] != 0x01)
}

// ErrFrame is wrapped by every decoding error.
var ErrFrame = errors.New("not a frame from the cooler")

// Decode reads one input report.
func Decode(b []byte) (Frame, error) {
	if len(b) < 6 || b[0] != reportIn || !bytes.Equal(b[1:3], magic) {
		return nil, fmt.Errorf("%w: % x", ErrFrame, b)
	}
	n := int(b[4])
	if n < 2 || 3+n >= len(b) {
		return nil, fmt.Errorf("%w: bad length: % x", ErrFrame, b)
	}
	end := 3 + n
	if checksum(b[3:end]) != b[end] {
		return nil, fmt.Errorf("%w: bad checksum: % x", ErrFrame, b)
	}
	code, payload := Code(b[3]), b[5:end]
	if code != status {
		return Reply{Code: code, Payload: bytes.Clone(payload)}, nil
	}
	if len(payload) < 11 {
		return nil, fmt.Errorf("%w: short status: % x", ErrFrame, b)
	}
	return Status{
		Asleep:   payload[0]&0x01 != 0,
		Gear:     int(payload[0]>>1&0x03) + 1,
		Supply:   int(payload[0] >> 5 & 0x03),
		Realtime: payload[1]&0x01 != 0,
		RPM:      int(binary.LittleEndian.Uint16(payload[3:])),
		Target:   int(binary.LittleEndian.Uint16(payload[5:])),
		Sequence: binary.LittleEndian.Uint16(payload[9:]),
	}, nil
}
