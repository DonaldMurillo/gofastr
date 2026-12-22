//go:build !js

package framework

import "net"

func (a *App) platformListener() (net.Listener, error) { return nil, nil }
