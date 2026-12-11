//go:build android

package ohoscompat

import "tailscale.com/net/netmon"

func updateDefaultRouteInterface(ifName string) {
	netmon.UpdateLastKnownDefaultRouteInterface(ifName)
}
