// Package noderender re-exports core-ui/noderender for Kiln callers.
package noderender

import corenoderender "github.com/DonaldMurillo/gofastr/core-ui/noderender"

// RenderNode walks a node tree and emits HTML.
var RenderNode = corenoderender.RenderNode

// RenderKind renders one node's element around pre-rendered children.
var RenderKind = corenoderender.RenderKind
