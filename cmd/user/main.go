// Command user exposes a local SOCKS5 proxy to the bound client over an encrypted P2P session.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/user"
)

type options struct {
	configPath string
	server     string
	key        string
	listen     string
}

func main() {
	var opts options
	flag.StringVar(&opts.configPath, "config", "", "path to the YAML config file")
	flag.StringVar(&opts.configPath, "c", "", "path to the YAML config file (same as --config)")
	flag.StringVar(&opts.server, "server", "", "vnray-user server TCP address (overrides config; default 127.0.0.1:9001)")
	flag.StringVar(&opts.key, "key", "", "vn-v1 user key (overrides config; falls back to VNRAY_USER_KEY)")
	flag.StringVar(&opts.listen, "listen", "", "local SOCKS5 listen address on a loopback IP (overrides config; default 127.0.0.1:1080)")
	flag.Parse()
	if flag.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unexpected positional arguments: %q\n", flag.Args())
		os.Exit(1)
	}
	cfg, err := resolveConfig(opts, os.Getenv("VNRAY_USER_KEY"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = user.RunSOCKS(ctx, cfg.Server, cfg.Key, cfg.Listen)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// resolveConfig merges built-in defaults, the config file, and command-line overrides; the key falls back to the environment.
func resolveConfig(opts options, envKey string) (config.User, error) {
	cfg := config.DefaultUser()
	if opts.configPath != "" {
		if err := config.Load(opts.configPath, &cfg); err != nil {
			return config.User{}, err
		}
	}
	if opts.server != "" {
		cfg.Server = opts.server
	}
	if opts.listen != "" {
		cfg.Listen = opts.listen
	}
	if opts.key != "" {
		cfg.Key = opts.key
	} else if cfg.Key == "" {
		cfg.Key = envKey
	}
	if err := cfg.Validate(); err != nil {
		return config.User{}, fmt.Errorf("invalid config: %w", err)
	}
	if cfg.Key == "" {
		return config.User{}, errors.New("missing vn-v1 user key: set key in the config file, set VNRAY_USER_KEY, or pass --key")
	}
	return cfg, nil
}
