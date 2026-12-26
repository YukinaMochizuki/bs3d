#!/bin/sh
# Runs the whole program on a real systemd against a simulated cooler: install, control, button, replug,
# stop, upgrade, and installs that must fail. It changes the machine it runs on, so give it a disposable one.
#
#	sh test/vm/run.sh <directory with the bs3d and coolersim binaries>
set -eu
bin=$(cd "$1" && pwd)
[ "$(id -u)" = 0 ] || { echo "run as root on a disposable machine" >&2; exit 1; }
work=$(mktemp -d)

say() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*"; state; journalctl -u bs3d --no-pager -n 40; exit 1; }
state() { curl -sf http://127.0.0.1:9900/state; }
press() { curl -sf -X POST "http://127.0.0.1:9900/$1"; }
metric() { curl -sf http://127.0.0.1:9836/metrics | grep "^$1 " | cut -d' ' -f2; }
# cooler <realtime> <rpm> [seconds]: the cooler gets there in time.
cooler() {
	for _ in $(seq "${3:-10}"); do
		if state | grep -q "\"Realtime\":$1,.*\"RPM\":$2,"; then echo "ok: realtime=$1 at $2 RPM"; return; fi
		sleep 1
	done
	fail "wanted realtime=$1 at $2 RPM"
}
temp() { echo "$1" > "$work/thermal/thermal_zone0/temp"; }

say "a simulated cooler and thermal zone"
modprobe uhid
systemctl stop bs3d coolersim 2>/dev/null || true
systemd-run --quiet --collect --unit coolersim "$bin/coolersim"
mkdir -p "$work/thermal/thermal_zone0"
chmod -R a+rX "$work"
echo test > "$work/thermal/thermal_zone0/type"
temp 50000
umount /sys/class/thermal 2>/dev/null || true
mount --bind "$work/thermal" /sys/class/thermal
sleep 2
grep -q 0005:000037D7:00001004 /sys/class/hidraw/hidraw*/device/uevent || fail "no hidraw node"
cat > "$work/config.yaml" <<'YAML'
listen: 127.0.0.1:9836
smoothing: { rise: 0s, fall: 0s }
sources:
  - name: test
    kind: thermal_zone
    zone: test
    critical: true
    curve: [{ temp: 40, rpm: 1000 }, { temp: 70, rpm: 4000 }]
YAML

say "install"
"$bin/bs3d" install -config "$work/config.yaml"
cooler true 2000
[ "$(systemctl is-enabled bs3d)" = enabled ] || fail "not enabled"
[ "$(metric bs3d_fan_rpm)" = 2000 ] || fail "metrics"
"$bin/bs3d" install -config "$work/config.yaml" 2>&1 | grep -q "up to date" || fail "installing the same again did something"

say "temperature moves the fan"
temp 65000; cooler true 3500 20
temp 50000; cooler true 2000 20

say "the button"
press click; sleep 5; cooler false 2400
[ "$(metric bs3d_manual)" = 1 ] || fail "not manual"
press off; sleep 5; cooler false 0
temp 80000; cooler true 4000 20
temp 50000; cooler true 2000 20

say "replugged"
press unplug; sleep 5
[ "$(metric bs3d_connected)" = 0 ] || fail "still connected"
press plug; cooler true 2000

say "a sensor that is gone"
mv "$work/thermal/thermal_zone0" "$work/thermal/gone"; cooler true 3200 20
mv "$work/thermal/gone" "$work/thermal/thermal_zone0"; cooler true 2000 20

say "a fan that does not turn"
press jam; sleep 63; [ "$(metric bs3d_fan_stuck)" = 1 ] || fail "not noticed"
press unjam; sleep 2; [ "$(metric bs3d_fan_stuck)" = 0 ] || fail "still stuck"

say "killed"
systemctl kill -s KILL bs3d; sleep 1; cooler true 2000
sleep 3; [ "$(metric bs3d_manual)" = 0 ] || fail "a restart was taken for the button"

say "stopped"
systemctl stop bs3d; cooler false 2400 1
systemctl start bs3d; cooler true 2000

say "a bad configuration is refused and nothing changes"
echo "typo: 1" > "$work/bad.yaml"
before=$(systemctl show -p MainPID bs3d)
if "$bin/bs3d" install -config "$work/bad.yaml"; then fail "accepted"; fi
[ "$before" = "$(systemctl show -p MainPID bs3d)" ] || fail "restarted"

say "a new configuration"
sed 's/rpm: 1000/rpm: 1600/' "$work/config.yaml" > "$work/new.yaml"
"$bin/bs3d" install -config "$work/new.yaml"
cooler true 2400
[ "$(metric bs3d_manual)" = 0 ] || fail "an upgrade was taken for the button"

say "a version that does not start is taken back"
cp /etc/systemd/system/bs3d.service "$work/unit"
mkdir -p /run/systemd/system/bs3d.service.d
# Fails only with the configuration installed next.
printf '[Service]\nExecStartPre=/bin/sh -c "! grep -q poison /etc/bs3d/config.yaml"\n' > /run/systemd/system/bs3d.service.d/test.conf
{ cat "$work/new.yaml"; echo "# poison"; } > "$work/poison.yaml"
if timeout 90 "$bin/bs3d" install -config "$work/poison.yaml"; then fail "reported as installed"; fi
cmp "$work/new.yaml" /etc/bs3d/config.yaml || fail "the configuration was not put back"
cooler true 2400
rm -r /run/systemd/system/bs3d.service.d; systemctl daemon-reload

say "sandbox"
systemd-analyze security --no-pager bs3d | tail -1
pid=$(systemctl show -p MainPID --value bs3d)
grep -q '^CapEff:.*0000000000000000$' "/proc/$pid/status" || fail "has capabilities"

say "a first install that does not start leaves nothing"
systemctl disable --now bs3d 2>/dev/null
rm -r /usr/local/bin/bs3d /etc/bs3d /etc/systemd/system/bs3d.service
mkdir -p /run/systemd/system/bs3d.service.d
printf '[Service]\nExecStartPre=/bin/false\n' > /run/systemd/system/bs3d.service.d/test.conf
if "$bin/bs3d" install -config "$work/config.yaml"; then fail "reported as installed"; fi
rm -r /run/systemd/system/bs3d.service.d; systemctl daemon-reload
if systemctl is-active -q bs3d; then fail "still running"; fi
left=$(find /usr/local/bin /etc/bs3d /etc/systemd/system -name '*bs3d*' ! -type d)
[ -z "$left" ] || fail "left behind: $left"

say "all good"
