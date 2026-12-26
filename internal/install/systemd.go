package install

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	sddbus "github.com/coreos/go-systemd/v22/dbus"
	"github.com/godbus/dbus/v5"
)

// Bus talks to a host's systemd over the host's D-Bus socket.
type Bus struct{ conn *sddbus.Conn }

// Dial connects to the bus of the host whose root directory is root.
func Dial(root string) (*Bus, error) {
	socket := filepath.Join(root, "run/dbus/system_bus_socket")
	conn, err := sddbus.NewConnection(func() (*dbus.Conn, error) {
		return dbus.Connect("unix:path=" + dbus.EscapeBusAddressValue(socket))
	})
	if err != nil {
		return nil, fmt.Errorf("the host's systemd, over %s: %w", socket, err)
	}
	return &Bus{conn}, nil
}

// Close ends the connection.
func (b *Bus) Close() { b.conn.Close() }

// Reload makes systemd read its unit files again.
func (b *Bus) Reload(ctx context.Context) error { return b.conn.ReloadContext(ctx) }

// Enable makes a unit start at boot.
func (b *Bus) Enable(ctx context.Context, unit string) error {
	_, _, err := b.conn.EnableUnitFilesContext(ctx, []string{unit}, false, false)
	return err
}

// Restart restarts a unit and waits for the outcome.
func (b *Bus) Restart(ctx context.Context, unit string) error {
	done := make(chan string, 1)
	if _, err := b.conn.RestartUnitContext(ctx, unit, "replace", done); err != nil {
		return err
	}
	select {
	case result := <-done:
		if result != "done" {
			return fmt.Errorf("starting %s: %s; see journalctl -u %s", unit, result, unit)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Remove stops a unit and disables it.
func (b *Bus) Remove(ctx context.Context, unit string) error {
	_, err := b.conn.DisableUnitFilesContext(ctx, []string{unit}, false)
	done := make(chan string, 1)
	if _, stop := b.conn.StopUnitContext(ctx, unit, "replace", done); stop != nil {
		return errors.Join(err, stop)
	}
	select {
	case <-done:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}

// Active says whether a unit runs and as which process.
func (b *Bus) Active(ctx context.Context, unit string) (bool, uint32, error) {
	state, err := b.conn.GetUnitPropertyContext(ctx, unit, "ActiveState")
	if err != nil {
		return false, 0, err
	}
	pid, err := b.conn.GetUnitTypePropertyContext(ctx, unit, "Service", "MainPID")
	if err != nil {
		return false, 0, err
	}
	n, _ := pid.Value.Value().(uint32)
	return state.Value.Value() == "active", n, nil
}
