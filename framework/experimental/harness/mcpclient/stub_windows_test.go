//go:build windows

package mcpclient

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeMCPStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "stub.go"), filepath.Join(dir, "stub-mcp.exe")
	const source = `package main

import (
  "bufio"
  "encoding/json"
  "fmt"
  "os"
  "strings"
)

func main() {
  mode := ""
  if len(os.Args) > 1 { mode = os.Args[1] }
  if mode == "env" && len(os.Args) > 2 {
    _ = os.WriteFile(os.Args[2], []byte(strings.Join(os.Environ(), "\n")+"\n"), 0644)
  }
  sc := bufio.NewScanner(os.Stdin)
  for sc.Scan() {
    var req map[string]json.RawMessage
    if json.Unmarshal(sc.Bytes(), &req) != nil { continue }
    var method string
    _ = json.Unmarshal(req["method"], &method)
    id := req["id"]
    if len(id) == 0 { id = []byte("null") }
    switch method {
    case "initialize":
      fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"protocolVersion\":\"2024-11-05\",\"capabilities\":{}}}\n", id)
    case "tools/list":
      if mode == "deep" {
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"a\",\"name\":\"amb-deep\"}]}}\n", id)
      } else {
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"echo\",\"description\":\"echoes\",\"inputSchema\":{\"type\":\"object\"}}]}}\n", id)
      }
    case "tools/call":
      switch mode {
      case "dup":
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":1,\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"amb-dup\"}]}}\n", id)
      case "fold":
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"ID\":1,\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"amb-fold\"}]}}\n", id)
      case "deep":
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"a\",\"Text\":\"amb-deep\"}]}}\n", id)
      case "flood":
        r := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"dup\"}]}}\n", id)
        fmt.Print(strings.Repeat(r, 5))
      case "huge":
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%q}\n", id, strings.Repeat("a", 5000000))
      default:
        fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"hello from stub\"}]}}\n", id)
      }
    }
  }
}
`
	if err := os.WriteFile(src, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-o", bin, src).CombinedOutput(); err != nil {
		t.Fatalf("build MCP stub: %v\n%s", err, out)
	}
	return bin
}
