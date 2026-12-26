// Command coolersim is a BS3 PRO made of software: a Bluetooth HID device the kernel believes in, through
// /dev/uhid, with a small HTTP interface in place of the button and the power plug.
//
//	POST /click /off /unplug /plug /jam /unjam
//	GET  /state
package main

import (
	"encoding/binary"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/fakecooler"
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
)

// From linux/uhid.h. An event is a u32 type and then the packed struct for that type.
const (
	uhidDestroy = 1
	uhidOutput  = 6
	uhidCreate2 = 11
	uhidInput2  = 12

	eventSize = 4376
	busBT     = 0x05
)

// descriptor is the cooler's own: 24 bytes in as report 1, 24 bytes out as report 2.
var descriptor = []byte{
	0x06, 0xA0, 0xFF, 0x09, 0xFF, 0xA1, 0xFF,
	0x85, 0x01, 0x09, 0xFF, 0x15, 0x00, 0x26, 0xFF, 0x00, 0x75, 0x08, 0x95, 0x18, 0x81, 0x02,
	0x85, 0x02, 0x09, 0xFF, 0x75, 0x08, 0x95, 0x18, 0x91, 0x02,
	0xC0,
}

type sim struct {
	mu     sync.Mutex
	cooler *fakecooler.Cooler
	dev    *os.File // nil while unplugged
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func (s *sim) plug() {
	dev, err := os.OpenFile("/dev/uhid", os.O_RDWR, 0)
	check(err)
	ev := make([]byte, eventSize)
	binary.NativeEndian.PutUint32(ev, uhidCreate2)
	b := ev[4:]
	copy(b, "Simulated BS3PRO") // name[128], phys[64], uniq[64]
	b = b[256:]
	binary.NativeEndian.PutUint16(b[0:], uint16(len(descriptor)))
	binary.NativeEndian.PutUint16(b[2:], busBT)
	binary.NativeEndian.PutUint32(b[4:], 0x37D7)
	binary.NativeEndian.PutUint32(b[8:], 0x1004)
	copy(b[20:], descriptor) // after version and country
	_, err = dev.Write(ev)
	check(err)
	s.dev = dev
	go s.receive(dev)
}

func (s *sim) unplug() {
	ev := make([]byte, 4)
	binary.NativeEndian.PutUint32(ev, uhidDestroy)
	_, err := s.dev.Write(ev)
	check(err)
	check(s.dev.Close())
	s.dev = nil
	s.cooler.PowerCycle()
}

func (s *sim) push(report []byte) {
	if s.dev == nil || report == nil {
		return
	}
	ev := make([]byte, 6, 6+len(report))
	binary.NativeEndian.PutUint32(ev, uhidInput2)
	binary.NativeEndian.PutUint16(ev[4:], uint16(len(report)))
	_, err := s.dev.Write(append(ev, report...))
	check(err)
}

func (s *sim) receive(dev *os.File) {
	ev := make([]byte, eventSize)
	for {
		if _, err := dev.Read(ev); err != nil {
			return // unplugged
		}
		if binary.NativeEndian.Uint32(ev) != uhidOutput {
			continue
		}
		size := binary.NativeEndian.Uint16(ev[4+4096:])
		s.mu.Lock()
		s.push(s.cooler.Receive(ev[4 : 4+size]))
		s.mu.Unlock()
	}
}

func main() {
	s := &sim{cooler: fakecooler.New()}
	s.plug()
	go func() {
		for range time.Tick(500 * time.Millisecond) {
			s.mu.Lock()
			s.push(s.cooler.Status())
			s.mu.Unlock()
		}
	}()
	for path, do := range map[string]func(){
		"POST /click":  func() { s.cooler.Click() },
		"POST /off":    func() { s.cooler.LongPress() },
		"POST /unplug": s.unplug,
		"POST /plug":   s.plug,
		"POST /jam":    func() { s.cooler.Jammed = true },
		"POST /unjam":  func() { s.cooler.Jammed = false },
	} {
		http.HandleFunc(path, func(http.ResponseWriter, *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			do()
		})
	}
	http.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		f, err := protocol.Decode(s.cooler.Status())
		check(err)
		check(json.NewEncoder(w).Encode(f))
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:9900", nil))
}
