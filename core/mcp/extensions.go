package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RegisterExtension advertises a named extension capability in discovery and
// initialization. Register during setup; duplicate names fail rather than
// silently replacing an existing contract. Capabilities are public metadata,
// not authorization or a way to register RPC methods.
func (s *Server) RegisterExtension(name string, capability map[string]any) error {
	if name == "" || len(name) > 256 || !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 || capability == nil {
		return fmt.Errorf("mcp: invalid extension capability")
	}
	raw, err := json.Marshal(capability)
	if err != nil {
		return fmt.Errorf("mcp: extension capability: %w", err)
	}
	if len(raw) > 64*1024 {
		return fmt.Errorf("mcp: extension capability too large")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.extensions[name]; exists {
		return fmt.Errorf("mcp: extension %q already registered", name)
	}
	if s.extensions == nil {
		s.extensions = make(map[string]json.RawMessage)
	}
	s.extensions[name] = raw
	return nil
}

func (s *Server) appendExtensionCapabilities(capabilities map[string]any) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.extensions) == 0 {
		return
	}
	extensions := make(map[string]json.RawMessage, len(s.extensions))
	for name, raw := range s.extensions {
		extensions[name] = append(json.RawMessage(nil), raw...)
	}
	capabilities["extensions"] = extensions
}
