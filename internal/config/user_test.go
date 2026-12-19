package config

import (
	"path/filepath"
	"testing"
)

func TestDefaultUser(t *testing.T) {
	u := DefaultUser()
	if err := u.Validate(); err != nil {
		t.Fatalf("default user config must be valid: %v", err)
	}
}

func TestUserValidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		user User
	}{
		{"empty server", User{Server: "", Listen: "127.0.0.1:1080"}},
		{"bad server port", User{Server: "127.0.0.1:0", Listen: "127.0.0.1:1080"}},
		{"empty listen", User{Server: "127.0.0.1:9001", Listen: ""}},
		{"public listen", User{Server: "127.0.0.1:9001", Listen: "0.0.0.0:1080"}},
		{"hostname listen", User{Server: "127.0.0.1:9001", Listen: "localhost:1080"}},
		{"bad listen port", User{Server: "127.0.0.1:9001", Listen: "127.0.0.1:70000"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.user.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	valid := []User{
		{Server: "127.0.0.1:9001", Listen: "127.0.0.1:1080"},
		{Server: "example.com:9001", Listen: "[::1]:1080"},
	}
	for _, u := range valid {
		if err := u.Validate(); err != nil {
			t.Fatalf("user config %+v invalid: %v", u, err)
		}
	}
}

func TestLoadUserExample(t *testing.T) {
	path := filepath.Join(repoRoot(t), "configs", "user.yaml")
	var u User
	if err := Load(path, &u); err != nil {
		t.Fatal(err)
	}
	if err := u.Validate(); err != nil {
		t.Fatalf("example user config invalid: %v", err)
	}
}
