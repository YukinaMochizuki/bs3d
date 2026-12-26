// Package hidraw finds the cooler among the kernel's HID devices and opens it.
package hidraw

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// hidID is how the kernel names a BS3 PRO connected over Bluetooth: bus, vendor and product.
const hidID = "HID_ID=0005:000037D7:00001004"

// ErrNotFound means no cooler is connected.
var ErrNotFound = errors.New("no BS3 PRO is connected over Bluetooth")

// Finder opens the cooler. After a reconnect the kernel may briefly show a second node that never says a
// word, so with several to choose from, each Open takes the next one.
type Finder struct {
	Root string // "/" but in tests
	next int
}

func (f *Finder) find() []string {
	events, _ := filepath.Glob(filepath.Join(f.Root, "sys/class/hidraw/hidraw*/device/uevent"))
	var found []string
	for _, p := range events {
		b, err := os.ReadFile(p)
		if err == nil && slices.Contains(strings.Split(string(b), "\n"), hidID) {
			found = append(found, filepath.Base(filepath.Dir(filepath.Dir(p))))
		}
	}
	return found
}

// Open opens a connected cooler. Every Read of it returns one report, and Close ends a Read in progress.
func (f *Finder) Open() (io.ReadWriteCloser, error) {
	nodes := f.find()
	if len(nodes) == 0 {
		return nil, ErrNotFound
	}
	node := nodes[f.next%len(nodes)]
	f.next++
	// Non-blocking makes the runtime poll it, which is what lets Close end a Read.
	return os.OpenFile(filepath.Join(f.Root, "dev", node), os.O_RDWR|syscall.O_NONBLOCK, 0)
}
