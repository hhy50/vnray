// Package client embeds vnray's existing client runtime without server dependencies.
package client

import (
	"context"

	runtime "github.com/hhy50/vnray/internal/client"
)

// Config defines the server, identity and key.
type Config = runtime.EmbeddedConfig

// Serve connects once and serves until cancellation or disconnect.
func Serve(ctx context.Context, cfg Config) error { return runtime.ServeEmbedded(ctx, cfg) }
