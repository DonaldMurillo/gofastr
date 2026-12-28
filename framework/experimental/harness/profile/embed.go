package profile

import (
	_ "embed"
	"fmt"
	"strings"
)

//go:embed default.toml
var defaultTOML string

//go:embed framework.toml
var frameworkTOML string

// Embedded parses the built-in profile "default" or "framework"; any other name is an error.
func Embedded(name string) (*Profile, error) {
	switch name {
	case "default":
		return Parse(strings.NewReader(defaultTOML))
	case "framework":
		return Parse(strings.NewReader(frameworkTOML))
	}
	return nil, fmt.Errorf("profile: no embedded profile %q", name)
}
