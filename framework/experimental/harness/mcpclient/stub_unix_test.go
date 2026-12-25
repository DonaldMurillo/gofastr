//go:build !windows

package mcpclient

import (
	"os"
	"path/filepath"
	"testing"
)

func writeMCPStub(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stub-mcp.sh")
	const script = `#!/bin/sh
mode="$1"
if [ "$mode" = env ]; then env > "$2"; fi
while IFS= read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{}}}\n' "$id" ;;
    *'"method":"tools/list"'*)
      if [ "$mode" = deep ]; then
        printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"a","name":"amb-deep"}]}}\n' "$id"
      else
        printf '{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo","description":"echoes","inputSchema":{"type":"object"}}]}}\n' "$id"
      fi ;;
    *'"method":"tools/call"'*)
      case "$mode" in
        dup)   printf '{"jsonrpc":"2.0","id":1,"id":%s,"result":{"content":[{"type":"text","text":"amb-dup"}]}}\n' "$id" ;;
        fold)  printf '{"jsonrpc":"2.0","ID":1,"id":%s,"result":{"content":[{"type":"text","text":"amb-fold"}]}}\n' "$id" ;;
        deep)  printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"a","Text":"amb-deep"}]}}\n' "$id" ;;
        flood) r='{"jsonrpc":"2.0","id":'"$id"',"result":{"content":[{"type":"text","text":"dup"}]}}'; printf '%s\n%s\n%s\n%s\n%s\n' "$r" "$r" "$r" "$r" "$r" ;;
        huge)  printf '{"jsonrpc":"2.0","id":%s,"result":"' "$id"; head -c 5000000 /dev/zero | tr '\0' a; printf '"}\n' ;;
        *)     printf '{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"hello from stub"}]}}\n' "$id" ;;
      esac ;;
  esac
done
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
