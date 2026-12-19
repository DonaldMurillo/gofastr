package effect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/DonaldMurillo/gofastr/kiln/internal/responsestatus"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Response is the HTTP status and JSON body produced by a route action.
type Response struct {
	Status int
	Body   any
}

// Resolve runs a response-producing action (respond_json or noop).
func Resolve(ctx context.Context, a world.Action, scope Scope) (Response, error) {
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	switch a.Kind {
	case "", world.ActionNoop:
		return Response{Status: http.StatusNoContent}, nil
	case world.ActionRespondJSON:
		return resolveJSON(a, scope)
	default:
		return Response{}, fmt.Errorf("effect: action %q does not produce a response", a.Kind)
	}
}

// WriteTo writes r as JSON to w.
func (r Response) WriteTo(w http.ResponseWriter) error {
	if r.Status == 0 {
		r.Status = http.StatusOK
	}
	if !responsestatus.Valid(r.Status) {
		return fmt.Errorf("effect: response status %d out of range (%d-%d)", r.Status, responsestatus.Min, responsestatus.Max)
	}
	var body []byte
	if r.Body != nil && r.Status != http.StatusNoContent &&
		r.Status != http.StatusResetContent && r.Status != http.StatusNotModified {
		data, err := json.Marshal(r.Body)
		if err != nil {
			return err
		}
		body = append(data, '\n')
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.Status)
	if len(body) == 0 {
		return nil
	}
	n, err := w.Write(body)
	if err == nil && n < len(body) {
		return io.ErrShortWrite
	}
	return err
}

func resolveJSON(a world.Action, s Scope) (Response, error) {
	status, err := resolveJSONStatus(a.Params, s)
	if err != nil {
		return Response{}, err
	}
	body, err := resolveJSONBody(a.Params, s)
	if err != nil {
		return Response{}, err
	}
	return Response{Status: status, Body: body}, nil
}

func resolveJSONStatus(params map[string]any, s Scope) (int, error) {
	v, ok := params["status"]
	if !ok || v == nil {
		return http.StatusOK, nil
	}
	if src, ok := v.(string); ok {
		out, err := evalExpr(src, s)
		if err != nil {
			return 0, fmt.Errorf("respond_json status: %w", err)
		}
		v = out
	}
	status, err := responsestatus.Literal(v)
	if err != nil {
		return 0, fmt.Errorf("respond_json status: %w", err)
	}
	if !responsestatus.Valid(status) {
		return 0, fmt.Errorf("respond_json status: %d out of range (%d-%d)", status, responsestatus.Min, responsestatus.Max)
	}
	return status, nil
}

func resolveJSONBody(params map[string]any, s Scope) (any, error) {
	v, ok := params["body"]
	if !ok {
		return nil, nil
	}
	src, ok := v.(string)
	if !ok {
		return v, nil
	}
	out, err := evalExpr(src, s)
	if err != nil {
		return nil, fmt.Errorf("respond_json body: %w", err)
	}
	return out, nil
}
