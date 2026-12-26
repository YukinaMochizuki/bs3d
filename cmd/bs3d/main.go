// Command bs3d sets the fan speed of a Flydigi BS3 PRO laptop cooler from the computer's temperatures.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	sd "github.com/coreos/go-systemd/v22/daemon"

	"github.com/YukinaMochizuki/bs3d/internal/config"
	"github.com/YukinaMochizuki/bs3d/internal/daemon"
	"github.com/YukinaMochizuki/bs3d/internal/hidraw"
	"github.com/YukinaMochizuki/bs3d/internal/install"
	"github.com/YukinaMochizuki/bs3d/internal/metrics"
	"github.com/YukinaMochizuki/bs3d/internal/sensor"
)

// version is set when a release is built.
var version = "dev"

const usage = `bs3d sets the fan speed of a Flydigi BS3 PRO laptop cooler from the computer's temperatures.

  bs3d run     [-config file]              control the fan
  bs3d check   [-config file]              say whether a configuration is good
  bs3d install [-config file] [-root dir]  put this program and a configuration on a host as a service
  bs3d version

The configuration is /etc/bs3d/config.yaml unless -config says otherwise.
`

func main() {
	log.SetFlags(0)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err := command(ctx, os.Args[1:])
	stop()
	if err != nil {
		log.Fatal(err)
	}
}

func command(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return errors.New("no command given")
	}
	fs := flag.NewFlagSet("bs3d "+args[0], flag.ExitOnError)
	path := fs.String("config", "/etc/bs3d/config.yaml", "the configuration `file`")
	switch args[0] {
	case "run":
		return withArgs(fs, args, func() error { return run(ctx, *path) })
	case "check":
		return withArgs(fs, args, func() error {
			_, err := config.Load(*path)
			if err == nil {
				fmt.Println(*path + " is good")
			}
			return err
		})
	case "install":
		root := fs.String("root", "/", "the host's root `directory`, when run in a container")
		return withArgs(fs, args, func() error { return installTo(ctx, *root, *path) })
	case "version":
		fmt.Println(version)
		return nil
	case "help", "-h", "-help", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("no command %q\n\n%s", args[0], usage)
}

func withArgs(fs *flag.FlagSet, args []string, do func() error) error {
	_ = fs.Parse(args[1:]) // exits on an error
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return do()
}

func run(ctx context.Context, path string) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	log.Printf("bs3d %s", version)
	exporter := new(metrics.Exporter)
	if cfg.Listen != "" {
		go exporter.Serve(ctx, cfg.Listen, log.Printf)
	}
	readers := make([]sensor.Reader, len(cfg.Sources))
	for i, s := range cfg.Sources {
		readers[i] = sensor.New(s)
	}
	finder := &hidraw.Finder{Root: "/"}
	notify(sd.SdNotifyReady)
	(&daemon.Daemon{
		Config: cfg, Version: version, Readers: readers, Open: finder.Open, Metrics: exporter,
		Alive: func() { notify(sd.SdNotifyWatchdog) }, Log: log.Printf,
	}).Run(ctx)
	return nil
}

// notify tells systemd, if it is what started us.
func notify(state string) {
	if _, err := sd.SdNotify(false, state); err != nil {
		log.Printf("telling systemd %q: %v", state, err)
	}
}

func installTo(ctx context.Context, root, path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	bus, err := install.Dial(root)
	if err != nil {
		return err
	}
	defer bus.Close()
	return install.Install(ctx, bus, install.Options{Root: root, Binary: self, Config: path}, log.Printf)
}
