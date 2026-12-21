package devmode

import _ "embed"

// FollowJS declares follow, the script that keeps an SSE stream open across a
// server restart. Every dev reload client reconnects through it.
//
//go:embed follow.js
var FollowJS string
