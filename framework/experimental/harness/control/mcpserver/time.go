package mcpserver

import "time"

func realKeepaliveTicker() *time.Ticker { return time.NewTicker(15 * time.Second) }
