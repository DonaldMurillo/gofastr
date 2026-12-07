package main

import (
	"context"
	_ "embed"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/mcp/openai"
)

//go:embed widget.html
var widgetBody string

//go:embed widget.js
var widgetScript string

const resourceURI = "ui://gofastr-extension-lab/notes.html"

func main() {
	srv, err := newLab()
	if err != nil {
		log.Fatal(err)
	}
	httpServer := &http.Server{
		Addr:              "127.0.0.1:8089",
		Handler:           srv.ServeSSE("/mcp"),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Print("Extension Lab listening on http://127.0.0.1:8089/mcp (local demo only)")
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func newLab() (*mcp.Server, error) {
	srv := mcp.NewServer()
	srv.SetRequireLoopbackHost(true)
	srv.SetServerInfo("gofastr-extension-lab", "0.1.0")
	srv.SetInstructions("Open Extension Lab to test interactive MCP widgets. Use synthetic notes only; no data is stored on the server.")
	html, err := (mcp.WidgetDocument{Title: "Extension Lab", Body: widgetBody, Script: openai.BridgeJS() + "\n" + widgetScript}).HTML()
	if err != nil {
		return nil, err
	}
	meta, err := openai.Entrypoints(openai.Global(), openai.Thread())
	if err != nil {
		return nil, err
	}
	resourceMeta, err := openai.DisplayMetadata([]openai.DisplayMode{openai.Inline, openai.Fullscreen}, openai.Inline)
	if err != nil {
		return nil, err
	}
	if err := srv.RegisterApp(mcp.AppConfig{
		Name:        "lab_open",
		Description: "Open the Extension Lab with an empty synthetic note.",
		InputSchema: map[string]any{"type": "object", "additionalProperties": false},
		Handler: func(_ context.Context, _ map[string]any) (any, error) {
			return noteResult(""), nil
		},
		ResourceURI:  resourceURI,
		HTML:         html,
		ToolMeta:     meta,
		ResourceMeta: resourceMeta,
		Annotations:  labAnnotations("Extension Lab"),
	}); err != nil {
		return nil, err
	}
	if err := srv.RegisterTool("lab_validate_note", "Validate or clear a synthetic note; no server-side writes.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"note": map[string]any{"type": "string", "maxLength": 240},
			},
			"required":             []string{"note"},
			"additionalProperties": false,
		}, validateNote, mcp.WithAnnotations(*labAnnotations("Validate note"))); err != nil {
		return nil, err
	}
	return srv, nil
}

func labAnnotations(title string) *mcp.Annotations {
	return &mcp.Annotations{
		Title:           title,
		ReadOnlyHint:    mcp.Bool(true),
		DestructiveHint: mcp.Bool(false),
		IdempotentHint:  mcp.Bool(true),
		OpenWorldHint:   mcp.Bool(false),
	}
}

func validateNote(_ context.Context, args map[string]any) (any, error) {
	note, _ := args["note"].(string)
	if !utf8.ValidString(note) || utf8.RuneCountInString(note) > 240 {
		return nil, &mcp.RPCError{Code: mcp.ErrInvalidParams, Message: "note must be a valid string of at most 240 characters"}
	}
	return noteResult(strings.TrimSpace(note)), nil
}

func noteResult(note string) mcp.ToolResult {
	return mcp.ToolResult{Structured: map[string]any{"note": note}}
}
