package appgen

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

func assertRespBodyBounded(t *testing.T, label, out string) {
	t.Helper()
	for i, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, "resp.Body") {
			continue
		}
		if strings.Contains(line, "io.LimitReader(resp.Body,") ||
			strings.Contains(line, "bufio.NewScanner(resp.Body)") ||
			strings.Contains(line, "resp.Body.Close()") {
			continue
		}
		t.Errorf("%s touches resp.Body with no size bound (line %d):\n%s", label, i+1, strings.TrimSpace(line))
	}
}

func TestSelfClientRedBodiesBounded(t *testing.T) {
	t.Parallel()
	out := renderCLISelfClient(selfClientRedFixtureSpec())
	assertRespBodyBounded(t, "SECURITY: [openapi-cli-doraw-unbounded] emitted self-client", out)
	assertNotContains(t, out, "io.ReadAll(resp.Body)", "json.NewDecoder(resp.Body)")
	assertRespBodyBounded(t, "control broken: pinned renderClient regressed", renderClient(bodyCapFixtureDecls()))
}

func selfClientRedFixtureSpec() cliSpec {
	return cliSpec{
		Binary: "demo", EnvPrefix: "DEMO", SelfClient: true,
		DefaultURL: "http://127.0.0.1:8080", TokenHeader: "Authorization", TokenPrefix: "Bearer ",
		Ops: []cliOp{{
			ID: "getImage", GoName: "GetImage", Command: "get-image", Summary: "Fetch one image",
			Method: "GET", PathTemplate: "/images/{id}",
			PathParams: []cliOpParam{{Name: "id", Flag: "id", GoType: "string", Required: true, In: "path"}},
		}},
	}
}

func TestNullableUnionFlagTypes(t *testing.T) {
	t.Parallel()
	for _, union := range []string{"oneOf", "anyOf"} {
		for schemaType, goType := range map[string]string{"string": "string", "integer": "int", "number": "float64", "boolean": "bool"} {
			t.Run(union+"/"+schemaType, func(t *testing.T) {
				schema := fmt.Sprintf(`{"%s":[{"type":"null"},{"type":%q}]}`, union, schemaType)
				doc := mustDecodeDoc(t, fmt.Sprintf(`{"openapi":"3.1.0","paths":{"/items":{"post":{"operationId":"create","parameters":[{"name":"q","in":"query","schema":%s}],"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"value":%s}}}}}}}}}`, schema, schema))
				spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "nullable"}, "client")
				mustNoErr(t, err)
				op := spec.Ops[0]
				if len(op.QueryParams) != 1 || op.QueryParams[0].GoType != goType || len(op.BodyFields) != 1 || op.BodyFields[0].GoType != goType {
					t.Fatalf("nullable union flags=%+v", op)
				}
			})
		}
	}
}

func TestMultiTypeUnionParameterNamesUnion(t *testing.T) {
	t.Parallel()
	for _, union := range []string{"oneOf", "anyOf"} {
		t.Run(union, func(t *testing.T) {
			doc := mustDecodeDoc(t, fmt.Sprintf(`{"openapi":"3.1.0","paths":{"/items":{"get":{"operationId":"list","parameters":[{"name":"q","in":"query","schema":{"%s":[{"type":"string"},{"type":"integer"},{"type":"null"}]}}]}}}}`, union))
			_, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "union"}, "client")
			assertErrContains(t, err, "multi-type parameter", `parameter "q"`, union)
		})
	}
}

func TestNullableUnionReferenceTypes(t *testing.T) {
	t.Parallel()
	for _, union := range []string{"oneOf", "anyOf"} {
		t.Run(union, func(t *testing.T) {
			doc := mustDecodeDoc(t, fmt.Sprintf(`{"openapi":"3.1.0","components":{"schemas":{"Value":{"type":"integer"},"Nil":{"type":"null"},"Choice":{"%s":[{"$ref":"#/components/schemas/Value"},{"$ref":"#/components/schemas/Nil"}]}}},"paths":{"/items":{"post":{"operationId":"create","parameters":[{"name":"q","in":"query","schema":{"$ref":"#/components/schemas/Choice"}}],"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"value":{"allOf":[{"$ref":"#/components/schemas/Choice"}]}}}}}}}}}}`, union))
			spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "nullable"}, "client")
			mustNoErr(t, err)
			op := spec.Ops[0]
			if op.QueryParams[0].GoType != "int" || len(op.BodyFields) != 1 || op.BodyFields[0].GoType != "int" {
				t.Fatalf("referenced nullable union flags=%+v", op)
			}
		})
	}
}

func TestRecursiveUnionBodyUsesRawJSON(t *testing.T) {
	t.Parallel()
	doc := mustDecodeDoc(t, `{"openapi":"3.1.0","components":{"schemas":{"Choice":{"anyOf":[{"type":"null"},{"$ref":"#/components/schemas/Choice"}]}}},"paths":{"/items":{"post":{"operationId":"create","requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"value":{"$ref":"#/components/schemas/Choice"}}}}}}}}}}`)
	spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "recursive"}, "client")
	mustNoErr(t, err)
	if op := spec.Ops[0]; op.BodyKind != "json" || len(op.BodyFields) != 0 {
		t.Fatalf("recursive union must retain raw JSON fallback: %+v", op)
	}
}

func TestNullableUnionCLIFlags(t *testing.T) {
	for _, union := range []string{"oneOf", "anyOf"} {
		t.Run(union, func(t *testing.T) {
			schema := fmt.Sprintf(`{"%s":[{"type":"string"},{"type":"null"}]}`, union)
			binary := buildOAPets(t, oaTempModule(t), fmt.Sprintf(`{"openapi":"3.1.0","paths":{"/items":{"post":{"operationId":"create","parameters":[{"name":"q","in":"query","schema":%s}],"requestBody":{"content":{"application/json":{"schema":{"type":"object","properties":{"value":%s}}}}}}}}}`, schema, schema))
			requests := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				requests <- fmt.Sprintf("%s:%v", r.URL.Query().Get("q"), body["value"])
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()
			cmd := exec.Command(binary, "create", "--url", server.URL, "--q", "search", "--value", "body")
			cmd.Env = oaCLIEnv(t)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("nullable flags failed: %v\n%s", err, output)
			}
			select {
			case req := <-requests:
				if req != "search:body" {
					t.Fatalf("request=%q", req)
				}
			default:
				t.Fatal("nullable flags did not send a request")
			}
		})
	}
}

func checkUnionRawJSONVariant(t *testing.T, refSibling, unionSchema, prop string) {
	t.Helper()
	doc := mustDecodeDoc(t, fmt.Sprintf(`{"openapi":"3.1.0","components":{"schemas":{"Base":{},"Alias":%s,"Value":%s}},
		"paths":{"/items":{"post":{"operationId":"create","requestBody":{"content":{"application/json":{"schema":{
		"type":"object","properties":{"count":%s,"label":{"type":"string"},"plain":{"$ref":"#/components/schemas/Base"}}}}}}}}}}`, refSibling, unionSchema, prop))
	spec, err := BuildOpenAPICLISpec(doc, CliOptions{Binary: "union"}, "client")
	mustNoErr(t, err)
	if len(spec.Ops) != 1 || spec.Ops[0].BodyKind != "json" {
		t.Fatalf("raw JSON unavailable: %+v", spec.Ops)
	}
	fields := spec.Ops[0].BodyFields
	if len(fields) != 2 || fields[0].Wire != "label" || fields[1].Wire != "plain" || fields[1].GoType != "string" {
		t.Errorf("union emitted scalar flags: %+v", fields)
	}
}

func TestUnionPropertiesUseRawJSON(t *testing.T) {
	for _, union := range []string{"oneOf", "anyOf"} {
		unionSchema := fmt.Sprintf(`{"%s":[{"type":"integer"},{"type":"boolean"}]}`, union)
		refSibling := fmt.Sprintf(`{"$ref":"#/components/schemas/Base","%s":[{"type":"integer"},{"type":"boolean"}]}`, union)
		for _, v := range []struct{ name, property string }{
			{"direct", unionSchema},
			{"allOf-ref", `{"allOf":[{"$ref":"#/components/schemas/Value"}]}`},
			{"ref-sibling", refSibling},
			{"ref-chain", `{"$ref":"#/components/schemas/Alias"}`},
			{"allOf-ref-sibling", fmt.Sprintf(`{"allOf":[%s,{"type":"integer"}]}`, refSibling)},
			{"ref-allOf-sibling", fmt.Sprintf(`{"$ref":"#/components/schemas/Base","allOf":[%s,{"type":"integer"}]}`, unionSchema)},
			{"allOf-typed", fmt.Sprintf(`{"allOf":[{"type":"integer"},%s]}`, unionSchema)},
		} {
			t.Run(union+"/"+v.name, func(t *testing.T) {
				checkUnionRawJSONVariant(t, refSibling, unionSchema, v.property)
			})
		}
	}
}

func TestRefUnionCLIUsesRawJSON(t *testing.T) {
	dir := oaTempModule(t)
	bin := buildOAPets(t, dir, `{"openapi":"3.1.0","components":{"schemas":{"Base":{}}},
	"paths":{"/items":{"post":{"operationId":"create","requestBody":{"content":{"application/json":{"schema":{
	"type":"object","properties":{
	"count":{"$ref":"#/components/schemas/Base","oneOf":[{"type":"integer"},{"type":"boolean"}]},
	"choice":{"$ref":"#/components/schemas/Base","anyOf":[{"type":"integer"},{"type":"boolean"}]}
	}}}}}}}}}`)
	bodies := make(chan map[string]any, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	for _, field := range []string{"count", "choice"} {
		cmd := exec.Command(bin, "create", "--url", server.URL, "--"+field, "7")
		cmd.Env = oaCLIEnv(t)
		if output, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("union flag --%s was accepted: %s", field, output)
		}
	}
	if len(bodies) != 0 {
		t.Fatalf("union flags sent %d requests", len(bodies))
	}
	cmd := exec.Command(bin, "create", "--url", server.URL, "--json", `{"count":7,"choice":true}`)
	cmd.Env = oaCLIEnv(t)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("raw JSON refused: %v\n%s", err, output)
	}
	select {
	case body := <-bodies:
		if body["count"] != float64(7) || body["choice"] != true {
			t.Errorf("raw JSON body=%v", body)
		}
	default:
		t.Fatal("raw JSON never reached the server")
	}
}
