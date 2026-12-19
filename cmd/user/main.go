// Command user exposes a local SOCKS5 proxy to the bound client over an encrypted P2P session.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/hhy50/vnray/internal/config"
	"github.com/hhy50/vnray/internal/logging"
	"github.com/hhy50/vnray/internal/protocol"
	"github.com/hhy50/vnray/internal/routine"
	"github.com/hhy50/vnray/internal/transport"
	"github.com/hhy50/vnray/internal/userclient"
)

const retryInterval = 5 * time.Second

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
	err = run(ctx, cfg)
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

func run(ctx context.Context, cfg config.User) error {
	req := protocol.UserAuthRequest{
		Key:  cfg.Key,
		Info: protocol.UserInfo{Name: "vnuser", OS: runtime.GOOS, Arch: runtime.GOARCH},
	}
	for ctx.Err() == nil {
		peer, err := userclient.DialDirect(ctx, cfg.Server, req)
		if err == nil {
			var lc net.ListenConfig
			ln, listenErr := lc.Listen(ctx, "tcp", cfg.Listen)
			if listenErr != nil {
				_ = peer.Close()
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("listen %s: %w", cfg.Listen, listenErr)
			}
			logging.Info("user: encrypted p2p session established", "listen", ln.Addr())
			serve(ctx, ln, peer)
			_ = peer.Close()
			err = errors.New("p2p session closed")
		}
		if ctx.Err() != nil {
			return nil
		}
		logging.Warn("user: retrying direct connection", "err", err, "after", retryInterval)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryInterval):
		}
	}
	return nil
}

func serve(ctx context.Context, ln net.Listener, peer *userclient.Client) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	routine.Go("user.listener.cancel", func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
		case <-peer.Done():
		}
		cancel()
		_ = ln.Close()
	})
	defer func() { cancel(); wg.Wait() }()
	for {
		local, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				logging.Warn("user: accept failed", "err", err)
			}
			return
		}
		wg.Add(1)
		routine.Go("user.listener.forward", func() {
			defer wg.Done()
			defer local.Close()
			if err := forward(ctx, local, peer); err != nil && ctx.Err() == nil {
				logging.Warn("user: forward failed", "err", err)
			}
		})
	}
}

type forwarder interface {
	ForwardContext(context.Context, protocol.Address) (net.Conn, error)
}

func forward(ctx context.Context, local net.Conn, peer forwarder) error {
	dest, err := socksRequest(ctx, local)
	if err != nil {
		return err
	}
	stream, err := peer.ForwardContext(ctx, dest)
	if err != nil {
		_ = socksReply(local, 5)
		return err
	}
	defer stream.Close()
	if err := socksReply(local, 0); err != nil {
		return err
	}
	if err := local.SetDeadline(time.Time{}); err != nil {
		return err
	}
	transport.ProxyBidirectional(local, stream, "user.p2p", transport.ProxyOptions{Context: ctx})
	return nil
}
