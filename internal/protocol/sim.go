package protocol

import "encoding/binary"

// The cooler's side of the protocol, for the simulated coolers the tests use.

// StatusReport is the report a cooler in state s pushes.
func StatusReport(s Status) []byte {
	payload := make([]byte, 11)
	payload[0] = byte(s.Gear-1)&0x03<<1 | 0x08 | byte(s.Supply)&0x03<<5
	if s.Asleep {
		payload[0] |= 0x01
	}
	payload[1] = 0x02
	if s.Realtime {
		payload[1] |= 0x01
	}
	payload[2] = 0x05
	binary.LittleEndian.PutUint16(payload[3:], uint16(s.RPM))
	binary.LittleEndian.PutUint16(payload[5:], uint16(s.Target))
	payload[7] = 0x01
	binary.LittleEndian.PutUint16(payload[9:], s.Sequence)
	return build(reportIn, status, payload)
}

// ReplyReport is the report that answers a command.
func ReplyReport(r Reply) []byte { return build(reportIn, r.Code, r.Payload) }

// ParseCommand reads a report the host sent.
func ParseCommand(b []byte) (Command, bool) {
	if len(b) != ReportLen || b[0] != reportOut {
		return Command{}, false
	}
	in := append([]byte{reportIn}, b[1:]...)
	f, err := Decode(in)
	r, ok := f.(Reply)
	if err != nil || !ok {
		return Command{}, false
	}
	c := Command{code: r.Code}
	if r.Code == SetRPM && len(r.Payload) == 2 {
		c.rpm = binary.LittleEndian.Uint16(r.Payload)
	}
	return c, true
}
