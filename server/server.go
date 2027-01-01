// Package server provides vnray's embedded data-plane server.
package server

import "github.com/hhy50/vnray/internal/core"

// Config configures the listener, authentication and connection callbacks.
type Config = core.EmbeddedConfig

// Server owns the listener, authenticated sessions and heartbeat scheduler.
type Server = core.EmbeddedServer

// Session exposes client identity, heartbeat status and temporary user credentials.
type Session = core.EmbeddedSession

// New constructs a server without opening sockets or creating a database.
func New(cfg Config) (*Server, error) { return core.NewEmbeddedServer(cfg) }
