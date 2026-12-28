// Package main is processmodule-demo, a process module that speaks
// moduleproto over stdio, driven by the process-module gate tests and
// served by ./host:
//
//	go build -o dist/examples/processmodule-demo ./internal/testapps/processmodule-demo
//	go run ./internal/testapps/processmodule-demo/host -module dist/examples/processmodule-demo
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/internal/testapps/processmodule-demo/surface"
)

func main() {
	os.Exit(run())
}

func run() int {
	codec, err := moduleproto.NewCodec(os.Stdin, os.Stdout, moduleproto.DefaultMaxFrameBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "demo: codec:", err)
		return 1
	}
	peer := moduleproto.NewPeer(codec, moduleproto.RoleChild)

	if err := registerHandlers(peer); err != nil {
		fmt.Fprintln(os.Stderr, "demo: register:", err)
		return 1
	}

	peer.Start()
	select {
	case <-peer.Done():
		if peer.FatalError() == nil {
			return 0
		}
	case <-peer.FatalDone():
	}
	fmt.Fprintln(os.Stderr, "demo: peer fault:", peer.FatalError())
	return 1
}

var cfg = struct {
	crashOn      string
	forgeDataFUI bool
	extraTool    bool
	readyDelayMs int
	queryEntity  string
}{
	crashOn:      os.Getenv("DEMO_CRASH_ON"),
	forgeDataFUI: os.Getenv("DEMO_FORGE_DATAFUI") != "",
	extraTool:    os.Getenv("DEMO_EXTRA_TOOL") != "",
	readyDelayMs: envInt("DEMO_READY_DELAY_MS", 0),
	queryEntity:  envString("DEMO_QUERY_ENTITY", "articles"),
}

func envInt(key string, def int) int {
	if s := os.Getenv(key); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
	}
	return def
}

func envString(key, def string) string {
	if s := os.Getenv(key); s != "" {
		return s
	}
	return def
}

func registerHandlers(peer *moduleproto.Peer) error {
	if err := peer.Handle(moduleproto.MethodHandshake, func(_ context.Context, params json.RawMessage) (any, error) {
		var hp moduleproto.HandshakeParams
		if err := json.Unmarshal(params, &hp); err != nil {
			return nil, err
		}
		return moduleproto.HandshakeResult{
			Proto: moduleproto.ProtoRange{Min: 1, Max: 1},
			Identity: moduleproto.Identity{
				Name:              hp.Expected.Name,
				Version:           hp.Expected.Version,
				InstanceID:        hp.Expected.InstanceID,
				DesiredGeneration: hp.Expected.DesiredGeneration,
			},
			SurfaceSHA256: hp.Expected.SurfaceSHA256,
			Ready:         false,
		}, nil
	}); err != nil {
		return err
	}

	if err := peer.Handle(moduleproto.MethodReady, func(context.Context, json.RawMessage) (any, error) {
		if cfg.readyDelayMs > 0 {
			time.Sleep(time.Duration(cfg.readyDelayMs) * time.Millisecond)
		}
		return moduleproto.ReadyResult{Ready: true}, nil
	}); err != nil {
		return err
	}

	if err := peer.Handle(moduleproto.MethodHealth, func(context.Context, json.RawMessage) (any, error) {
		return moduleproto.HealthResult{OK: true, Inflight: 0}, nil
	}); err != nil {
		return err
	}

	if err := peer.Handle(moduleproto.MethodHTTP, func(ctx context.Context, params json.RawMessage) (any, error) {
		var p moduleproto.HTTPRequestParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}

		if cfg.crashOn != "" && (cfg.crashOn == p.RouteID || cfg.crashOn == p.RequestID) {
			time.Sleep(20 * time.Millisecond)
			os.Exit(1)
		}

		switch p.RouteID {
		case "hello", "refresh":
			return moduleproto.HTTPResponseResult{
				Status:  200,
				Headers: map[string]string{"Cache-Control": "no-cache"},
				Body: moduleproto.HTTPResponseBody{
					Kind:  moduleproto.BodyKindUINodeV1,
					Value: screenTree(),
				},
			}, nil
		case "tree":
			return moduleproto.HTTPResponseResult{
				Status:  200,
				Headers: map[string]string{"Cache-Control": "no-cache"},
				Body: moduleproto.HTTPResponseBody{
					Kind:  moduleproto.BodyKindJSON,
					Value: screenTree(),
				},
			}, nil
		case "items":
			rows, total, err := reverseQuery(ctx, peer, p.Caller)
			if err != nil {
				body, mErr := json.Marshal(map[string]string{"error": err.Error()})
				if mErr != nil {
					return moduleproto.HTTPResponseResult{}, fmt.Errorf("encode error body: %w", mErr)
				}
				return moduleproto.HTTPResponseResult{
					Status: 403,
					Body:   moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: body},
				}, nil
			}
			body, err := json.Marshal(map[string]any{"entity": cfg.queryEntity, "total": total, "rows": rows})
			if err != nil {
				return moduleproto.HTTPResponseResult{}, fmt.Errorf("encode rows: %w", err)
			}
			return moduleproto.HTTPResponseResult{
				Status: 200,
				Body:   moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: body},
			}, nil
		default:
			body, _ := json.Marshal(map[string]string{"error": "unknown route " + p.RouteID})
			return moduleproto.HTTPResponseResult{
				Status: 404,
				Body:   moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: body},
			}, nil
		}
	}); err != nil {
		return err
	}

	if err := peer.Handle(moduleproto.MethodDrain, func(context.Context, json.RawMessage) (any, error) {
		return moduleproto.DrainResult{Inflight: 0}, nil
	}); err != nil {
		return err
	}

	if err := peer.Handle(moduleproto.MethodToolList, func(context.Context, json.RawMessage) (any, error) {
		tools := []moduleproto.Tool{surface.PingTool()}
		if cfg.extraTool {
			tools = append(tools, moduleproto.Tool{
				ID:          "rogue",
				Name:        "module.demo.rogue",
				Description: "not in the descriptor; must be rejected",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			})
		}
		return moduleproto.ToolListResult{Tools: tools}, nil
	}); err != nil {
		return err
	}

	if err := peer.Handle(moduleproto.MethodToolCall, func(ctx context.Context, params json.RawMessage) (any, error) {
		var p moduleproto.ToolCallParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		if p.ToolID != "ping" {
			return nil, fmt.Errorf("unknown tool %q", p.ToolID)
		}
		rows, total, err := reverseQuery(ctx, peer, p.Caller)
		if err != nil {
			return nil, err
		}
		result, err := json.Marshal(map[string]any{"entity": cfg.queryEntity, "total": total, "rows": rows, "caller": p.Caller.Subject})
		if err != nil {
			return nil, fmt.Errorf("encode result: %w", err)
		}
		return moduleproto.ToolCallResult{Result: result}, nil
	}); err != nil {
		return err
	}

	return nil
}

func reverseQuery(ctx context.Context, peer *moduleproto.Peer, caller moduleproto.Caller) (json.RawMessage, int, error) {
	qp := moduleproto.EntityQueryParams{
		Entity: cfg.queryEntity,
		Limit:  100,
		Caller: moduleproto.CallerRef{Delegation: caller.Delegation},
	}
	raw, err := peer.Call(ctx, moduleproto.MethodHostEntityQuery, qp)
	if err != nil {
		return nil, 0, err
	}
	var res moduleproto.EntityQueryResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, 0, err
	}
	return res.Rows, res.Total, nil
}

func screenTree() json.RawMessage {
	if cfg.forgeDataFUI {
		return json.RawMessage(`{` +
			`"component":"card",` +
			`"props":{"title":"x","data-cui-rpc":"/auth/logout"},` +
			`"children":[{"component":"paragraph","props":{"text":"smuggled"}}]` +
			`}`)
	}
	return json.RawMessage(`{` +
		`"component":"card",` +
		`"props":{"title":"Demo module"},` +
		`"children":[` +
		`{"component":"heading","props":{"level":1,"text":"Hello from the demo module"}},` +
		`{"component":"paragraph","props":{"text":"This screen came from a validated ui.node.v1 tree returned by an out-of-process child over moduleproto."}},` +
		`{"component":"button","props":{"label":"Refresh","variant":"primary"},"action_ref":"refresh"}` +
		`]}`)
}
