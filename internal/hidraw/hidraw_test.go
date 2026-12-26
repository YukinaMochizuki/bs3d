package hidraw

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpen(t *testing.T) {
	root := t.TempDir()
	node := func(name, id string) {
		dir := filepath.Join(root, "sys/class/hidraw", name, "device")
		if err := errors.Join(
			os.MkdirAll(dir, 0o755), os.MkdirAll(filepath.Join(root, "dev"), 0o755),
			os.WriteFile(filepath.Join(dir, "uevent"), []byte("DRIVER=hid-generic\nHID_ID="+id+"\nHID_NAME=x\n"), 0o644),
			os.WriteFile(filepath.Join(root, "dev", name), nil, 0o600),
		); err != nil {
			t.Fatal(err)
		}
	}
	f := &Finder{Root: root}
	node("hidraw0", "0003:0000046D:0000C52B") // some mouse
	node("hidraw1", "0003:000037D7:00001004") // the cooler over USB, which speaks a different framing
	node("hidraw2", "0005:000037D7:00001002") // another model
	if _, err := f.Open(); !errors.Is(err, ErrNotFound) {
		t.Errorf("%v", err)
	}

	node("hidraw3", "0005:000037D7:00001004")
	node("hidraw4", "0005:000037D7:00001004")
	seen := map[string]bool{}
	for range 2 {
		p, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		seen[filepath.Base(p.(*os.File).Name())] = true
		_ = p.Close()
	}
	if !seen["hidraw3"] || !seen["hidraw4"] {
		t.Errorf("opened %v, want both in turn", seen)
	}
}
