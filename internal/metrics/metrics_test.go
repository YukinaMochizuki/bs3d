package metrics

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YukinaMochizuki/bs3d/internal/control"
	"github.com/YukinaMochizuki/bs3d/internal/protocol"
)

func render(s State) string {
	var b strings.Builder
	Write(&b, s)
	return b.String()
}

func TestWrite(t *testing.T) {
	got := render(State{
		Version: "v1", Config: "c1", Connects: 2,
		Control: control.Snapshot{
			Want: control.Want{RPM: 1700}, Connected: true, Seen: true, Refused: 1,
			Status: protocol.Status{Realtime: true, RPM: 1650, Target: 1700, Supply: 3},
		},
		Sources: []control.Source{
			{Name: "board", State: control.Readable, Temp: 41.5, Smoothed: 40, Demand: 1700},
			{Name: "gpu", State: control.Absent},
			{Name: "early"},
			{Name: "nvme", State: control.Unreadable},
		},
	})
	for _, line := range []string{
		`bs3d_build_info{version="v1"} 1`, `bs3d_config_info{sha256="c1"} 1`, "bs3d_connected 1", "bs3d_connects_total 2", "bs3d_speed_refused_total 1",
		"bs3d_manual 0", "bs3d_fan_stuck 0", "bs3d_wanted_rpm 1700", "bs3d_fan_rpm 1650", "bs3d_fan_target_rpm 1700",
		"bs3d_asleep 0", "bs3d_realtime 1", "bs3d_supply_level 3",
		`bs3d_source_readable{source="board"} 1`, `bs3d_source_readable{source="nvme"} 0`,
		`bs3d_source_celsius{source="board"} 41.5`, `bs3d_source_smoothed_celsius{source="board"} 40`,
		`bs3d_source_demand_rpm{source="board"} 1700`,
	} {
		if !strings.Contains(got, "\n"+line+"\n") {
			t.Errorf("no line %q in:\n%s", line, got)
		}
	}
	if strings.Contains(got, "gpu") || strings.Contains(got, "early") || strings.Contains(got, `celsius{source="nvme"}`) {
		t.Errorf("shows a temperature that was not read:\n%s", got)
	}
}

func TestDisconnectedShowsNoOldNumbers(t *testing.T) {
	got := render(State{Control: control.Snapshot{Status: protocol.Status{RPM: 1650}}})
	if strings.Contains(got, "bs3d_fan_rpm") || !strings.Contains(got, "\nbs3d_connected 0\n") {
		t.Error(got)
	}
}

func TestHandler(t *testing.T) {
	for path, want := range map[string]int{"/metrics": 200, "/": 404} {
		w := httptest.NewRecorder()
		new(Exporter).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		if w.Code != want {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestServeKeepsTryingToBind(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := taken.Addr().String()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var lines []string
		go new(Exporter).Serve(ctx, addr, func(f string, _ ...any) { lines = append(lines, f) })
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if len(lines) != 1 {
			t.Errorf("logged %q; one line per outage is enough", lines)
		}
		cancel()
		synctest.Wait()
	})
	_ = taken.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	up := make(chan struct{})
	go new(Exporter).Serve(ctx, addr, func(string, ...any) { close(up) })
	<-up
	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck // a test's response
	if body, _ := io.ReadAll(resp.Body); !strings.Contains(string(body), "bs3d_connected 0") {
		t.Errorf("%s", body)
	}
}
