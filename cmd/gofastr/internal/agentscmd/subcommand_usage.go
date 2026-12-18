package agentscmd

import (
	"fmt"
)

func printAgentsUsage() {
	fmt.Println(`Usage: gofastr agents [init|sync|skill] [dir]

Generate or refresh AGENTS.md in dir (default: the current directory).
init and sync also delete the detail files older releases generated under
.agents/ or agents/; files without the generated header stay.

  init             write a fresh AGENTS.md (errors if it exists; use 'sync' to refresh)
  sync             regenerate the battery table between the markers in AGENTS.md
  skill [--force]  emit a host-skill snippet for an agent that edits this project;
                   --force replaces a hand-written SKILL.md`)
}
