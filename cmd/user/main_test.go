package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "user.yaml")
	content := "server: 10.0.0.1:9001\nkey: file-key\nlisten: 127.0.0.1:1081\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := resolveConfig(options{configPath: path}, "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "10.0.0.1:9001" || cfg.Key != "file-key" || cfg.Listen != "127.0.0.1:1081" {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	cfg, err = resolveConfig(options{
		configPath: path,
		server:     "127.0.0.1:9002",
		key:        "flag-key",
		listen:     "127.0.0.1:1082",
	}, "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "127.0.0.1:9002" || cfg.Key != "flag-key" || cfg.Listen != "127.0.0.1:1082" {
		t.Fatalf("flags did not override config: %+v", cfg)
	}

	cfg, err = resolveConfig(options{}, "env-key")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "127.0.0.1:9001" || cfg.Key != "env-key" || cfg.Listen != "127.0.0.1:1080" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	if _, err := resolveConfig(options{}, ""); err == nil || !strings.Contains(err.Error(), "missing vn-v1 user key") {
		t.Fatalf("expected missing key error, got %v", err)
	}
	if _, err := resolveConfig(options{listen: "0.0.0.0:1080"}, "env-key"); err == nil {
		t.Fatal("expected non-loopback listen error")
	}
}
