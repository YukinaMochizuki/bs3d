# bs3d

A Linux daemon that sets the fan speed of a [Flydigi BS3 PRO](https://www.flydigi.com/) laptop cooler from the
computer's temperatures. It talks to the cooler over Bluetooth, so the cooler can hang on its own power supply.

- Each temperature (thermal zones, hwmon sensors, an NVIDIA GPU) has its own curve; the one that asks for the
  most wins. Temperatures are smoothed, and small changes are not sent.
- When it cannot see, it does not guess low: a sensor that cannot be read sets a least speed, and one that
  hangs does not hold up the others.
- The button on the cooler keeps working. A press, whether it changes the gear or switches the cooler off, is
  respected for two hours, unless something gets too hot or the critical temperatures cannot be read.
- It reconnects by itself, and when it stops it hands the fan back to the cooler's own gears.
- It shows what it does as Prometheus metrics.

Only the BS3 PRO, only over Bluetooth. Lighting and the stored gear speeds are left alone.

## Pairing

The cooler must be paired **and bonded**, or the kernel gives it no device. The adapter has to be pairable for
that:

```
$ bluetoothctl --agent NoInputNoOutput
> pairable on
> scan on                  # until "FlyDigi BS3PRO" shows up
> pair <address>
> trust <address>
> pairable off
```

`bluetoothctl info <address>` should say `Bonded: yes`, and one of `/sys/class/hidraw/*/device/uevent` should
contain `0005:000037D7:00001004`.

## Installing

`bs3d install` copies the program to `/usr/local/bin`, the configuration to `/etc/bs3d/config.yaml`, writes a
systemd unit, starts it and checks that it stays up. Run again, it changes only what is different. A bad
configuration is refused before anything is touched, and if a new version does not stay up the previous one is
put back (a first install that fails is removed again); all of these exit with an error.

```
sudo bs3d install -config my-config.yaml
```

Start from [config.example.yaml](config.example.yaml), which explains every setting. `bs3d check` checks a file.
Choose your own numbers: hold a few fixed speeds under a steady load (a curve with one point is a fixed speed)
and see what the temperatures settle at.

### Installing from the image

A deployment that only knows containers can run the image once per release:

```yaml
services:
  install:
    image: ghcr.io/yukinamochizuki/bs3d:main
    command: [install, -root, /host, -config, /config.yaml]
    network_mode: none
    volumes:
      - ./config.yaml:/config.yaml:ro
      - /usr/local/bin:/host/usr/local/bin
      - /etc/bs3d:/host/etc/bs3d
      - /etc/systemd/system:/host/etc/systemd/system
      - /run/dbus/system_bus_socket:/host/run/dbus/system_bus_socket
```

All of these mounts are needed; the installer refuses to run when one is missing. This container can do anything
on the host, since it installs a service there.

### Removing

```
sudo systemctl disable --now bs3d
sudo rm -r /usr/local/bin/bs3d /etc/bs3d /etc/systemd/system/bs3d.service
```

## What it does when

| Situation | What happens |
|---|---|
| A source cannot be read for 10 s, or hangs for up to 35 s | at least `fault.any_rpm`, and no less than it asked for last |
| A critical source, or all of them, cannot be read | at least `fault.critical_rpm`; ends a manual period |
| The NVIDIA driver is not loaded | the GPU is ignored; `nvidia-smi` is not run, as it might load the driver |
| The button is pressed | manual for `manual_for`; a curve at `max_rpm`, a reconnect, or a restart of bs3d ends it early, and switches a cooler that is off back on |
| The link is lost | looks for the cooler every 2 s and applies the speed again |
| bs3d stops | the cooler goes back to its selected gear |
| bs3d is killed or hangs | systemd restarts it; until then the cooler holds its last speed |
| The fan stands still for a minute | `bs3d_fan_stuck` is 1. Only switching the cooler off and on with its button is known to clear this |

## Metrics

At `/metrics` of `listen`. What is not known is left out rather than shown as 0.

| Metric | |
|---|---|
| `bs3d_connected` | the cooler is connected and reporting |
| `bs3d_fan_rpm`, `bs3d_fan_target_rpm`, `bs3d_wanted_rpm` | measured; what the cooler aims for; what the curves ask for |
| `bs3d_manual`, `bs3d_asleep`, `bs3d_realtime` | the button is respected; the cooler is off; it follows bs3d |
| `bs3d_fan_stuck` | the fan stands still although it should turn |
| `bs3d_supply_level` | 3 allows full speed |
| `bs3d_source_readable`, `_celsius`, `_smoothed_celsius`, `_demand_rpm` | per `source` |
| `bs3d_connects_total`, `bs3d_speed_refused_total` | |
| `bs3d_build_info`, `bs3d_config_info` | the version, and the start of the configuration's SHA-256 |

## Safety

The cooler has commands that erase its firmware and its settings. bs3d can encode four commands (wake, enter and
leave realtime mode, set a speed) and refuses to encode any other; a test tries all 256. The service has no
capabilities and can open no devices but HID and the GPU's.

## Developing

`mise run test`, `mise run lint`, `mise run build`. `mise run test:vm` runs everything on a real systemd against
a simulated cooler; it installs things and mounts over `/sys/class/thermal`, so give it a disposable machine.

The protocol was worked out by [flydigictl](https://github.com/ElXreno/flydigictl) (MIT, see [NOTICE](NOTICE)),
which also does lighting, USB and the other BS models.
