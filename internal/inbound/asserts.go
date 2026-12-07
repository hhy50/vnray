package inbound

import (
	"github.com/hhy50/vnray/internal/plugin"
)

var (
	_ plugin.UserSyncer            = (*V2RayPlugin)(nil)
	_ plugin.UserSyncer            = (*SSPlugin)(nil)
	_ plugin.TLSSetter             = (*V2RayPlugin)(nil)
	_ plugin.TrafficConsumer       = (*V2RayPlugin)(nil)
	_ plugin.TrafficConsumer       = (*SSPlugin)(nil)
	_ plugin.TrafficConsumer       = (*VNRayUserPlugin)(nil)
	_ plugin.VLESSTLSConsumer      = (*V2RayPlugin)(nil)
	_ plugin.SessionConfigConsumer = (*VNRayUserPlugin)(nil)
	_ plugin.DrainGateBinder       = (*V2RayPlugin)(nil)
	_ plugin.DrainGateBinder       = (*SSPlugin)(nil)
	_ plugin.DrainGateBinder       = (*VNRayUserPlugin)(nil)
)
