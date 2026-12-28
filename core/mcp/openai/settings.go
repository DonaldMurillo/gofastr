package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

// Setting describes a native primitive setting. Additional constraints belong
// to the application until this adapter supports them.
type Setting struct {
	Title       string
	Description string
	Type        string
	Enum        []string
}

// SettingsConfig binds native settings to caller-scoped application storage.
// Both gates are mandatory. Update atomically applies a validated patch and
// returns every effective setting for that caller.
type SettingsConfig struct {
	ReadTool   string
	UpdateTool string
	Fields     map[string]Setting
	ReadGate   func(context.Context) error
	UpdateGate func(context.Context) error
	Read       func(context.Context) (map[string]any, error)
	Update     func(context.Context, map[string]any) (map[string]any, error)
}

func nonblank(s string) bool { return strings.TrimSpace(s) != "" && strings.TrimSpace(s) == s }

func settingsProperties(fields map[string]Setting) (map[string]any, error) {
	if len(fields) == 0 || len(fields) > 100 {
		return nil, fmt.Errorf("openai: settings need 1 to 100 fields")
	}
	props := make(map[string]any, len(fields))
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		field := fields[name]
		if !nonblank(name) || !nonblank(field.Title) {
			return nil, fmt.Errorf("openai: settings require a name and title")
		}
		if err := validateSetting(field); err != nil {
			return nil, err
		}
		prop := map[string]any{"type": field.Type, "title": field.Title}
		if field.Description != "" {
			prop["description"] = field.Description
		}
		if len(field.Enum) != 0 {
			prop["enum"] = slices.Clone(field.Enum)
		}
		props[name] = prop
	}
	return props, nil
}

func validateSetting(field Setting) error {
	switch field.Type {
	case "boolean", "string", "number", "integer":
	default:
		return fmt.Errorf("openai: unsupported settings type %q", field.Type)
	}
	if len(field.Enum) != 0 && field.Type != "string" {
		return fmt.Errorf("openai: settings enum requires string type")
	}
	return nil
}

func objectSchema(props map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) != 0 {
		schema["required"] = required
	}
	return schema
}

func settingResult(values, schema map[string]any, includeSchema bool) (mcp.ToolResult, error) {
	if values == nil {
		return mcp.ToolResult{}, fmt.Errorf("openai: settings values missing")
	}
	if err := mcp.ValidateToolArguments(schema, values); err != nil {
		return mcp.ToolResult{}, err
	}
	if _, err := json.Marshal(values); err != nil {
		return mcp.ToolResult{}, err
	}
	out := map[string]any{"values": values}
	if includeSchema {
		out["schema"] = schema
	}
	return mcp.ToolResult{Structured: out}, nil
}

func settingsReadHandler(cfg SettingsConfig, schema map[string]any) mcp.ToolHandler {
	return func(ctx context.Context, _ map[string]any) (any, error) {
		values, err := cfg.Read(ctx)
		if err != nil {
			return nil, err
		}
		return settingResult(values, schema, true)
	}
}

func settingsUpdateHandler(cfg SettingsConfig, patchSchema, completeSchema map[string]any) mcp.ToolHandler {
	return func(ctx context.Context, args map[string]any) (any, error) {
		//gofastr:allow(laxcoerce) the !ok branch refuses the call with an isError result; it never reads a wrong type as no patch
		patch, ok := args["set"].(map[string]any)
		if !ok || len(patch) == 0 {
			return mcp.ToolResult{IsError: true, Content: []mcp.Content{mcp.TextContent("settings patch must not be empty")}}, nil
		}
		if err := mcp.ValidateToolArguments(patchSchema, patch); err != nil {
			return mcp.ToolResult{IsError: true, Content: []mcp.Content{mcp.TextContent("invalid settings patch")}}, nil
		}
		values, err := cfg.Update(ctx, patch)
		if err != nil {
			return nil, err
		}
		return settingResult(values, completeSchema, false)
	}
}

func settingsAnnotations(title string, readOnly bool) mcp.Annotations {
	return mcp.Annotations{
		Title: title, ReadOnlyHint: mcp.Bool(readOnly), DestructiveHint: mcp.Bool(!readOnly),
		IdempotentHint: mcp.Bool(readOnly), OpenWorldHint: mcp.Bool(false),
	}
}

// RegisterSettings installs the two gated tools and advertises native settings.
// Call at server setup, not concurrently with other registry changes.
func RegisterSettings(s *mcp.Server, cfg SettingsConfig) error {
	if s == nil || !nonblank(cfg.ReadTool) || !nonblank(cfg.UpdateTool) || cfg.ReadTool == cfg.UpdateTool ||
		cfg.ReadGate == nil || cfg.UpdateGate == nil || cfg.Read == nil || cfg.Update == nil {
		return fmt.Errorf("openai: invalid settings registration")
	}
	props, err := settingsProperties(cfg.Fields)
	if err != nil {
		return err
	}
	complete := objectSchema(props, slices.Sorted(maps.Keys(props))...)
	patch := objectSchema(props)
	patch["minProperties"] = 1
	if err := registerSettingsRead(s, cfg, complete); err != nil {
		return err
	}
	if err := registerSettingsUpdate(s, cfg, patch, complete); err != nil {
		s.UnregisterTool(cfg.ReadTool)
		return err
	}
	err = s.RegisterExtension("openai/settings", map[string]any{"readTool": cfg.ReadTool, "updateTool": cfg.UpdateTool})
	if err != nil {
		s.UnregisterTool(cfg.ReadTool)
		s.UnregisterTool(cfg.UpdateTool)
	}
	return err
}

func registerSettingsRead(s *mcp.Server, cfg SettingsConfig, schema map[string]any) error {
	output := objectSchema(map[string]any{"schema": map[string]any{"type": "object"}, "values": schema}, "schema", "values")
	return s.RegisterTool(cfg.ReadTool, "Read the caller's settings", objectSchema(map[string]any{}),
		settingsReadHandler(cfg, schema), mcp.WithToolGate(cfg.ReadGate),
		mcp.WithAnnotations(settingsAnnotations("Read settings", true)), mcp.WithOutputSchema(output))
}

func registerSettingsUpdate(s *mcp.Server, cfg SettingsConfig, patch, complete map[string]any) error {
	output := objectSchema(map[string]any{"values": complete}, "values")
	input := objectSchema(map[string]any{"set": patch}, "set")
	return s.RegisterTool(cfg.UpdateTool, "Update the caller's settings", input,
		settingsUpdateHandler(cfg, patch, complete), mcp.WithToolGate(cfg.UpdateGate),
		mcp.WithAnnotations(settingsAnnotations("Update settings", false)), mcp.WithOutputSchema(output))
}
