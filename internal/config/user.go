package config

import (
	"fmt"
	"net"
)

// User is the vnuser client configuration.
type User struct {
	Server string `yaml:"server"`
	Key    string `yaml:"key"`
	Listen string `yaml:"listen"`
}

// DefaultUser returns the built-in defaults: a loopback SOCKS5 listener and a local vnray-user server.
func DefaultUser() User {
	return User{Server: "127.0.0.1:9001", Listen: "127.0.0.1:1080"}
}

// Validate checks the server and listen addresses; the key may be empty and supplied by the environment.
func (u User) Validate() error {
	if err := validateAddress("server", u.Server); err != nil {
		return err
	}
	if err := validateAddress("listen", u.Listen); err != nil {
		return err
	}
	host, _, err := splitHostPort(u.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("listen: host %q must be a loopback IP", host)
	}
	return nil
}
