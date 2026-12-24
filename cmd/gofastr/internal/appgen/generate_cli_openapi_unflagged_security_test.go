package appgen

import (
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

const unflaggedDoc = `{"openapi":"3.0.3",
  "components":{"schemas":{"Stamp":{"type":"object","readOnly":true}}},"paths":{
  "/pets":{"post":{"operationId":"createPet","requestBody":{"required":true,"content":{"application/json":{"schema":{
      "type":"object","required":["name","id","owner","stamp"],
      "properties":{"name":{"type":"string"},"id":{"type":"string","readOnly":true},"owner":{"type":"object","readOnly":true},"stamp":{"$ref":"#/components/schemas/Stamp"}}}}}}}},
  "/hooks":{
    "post":{"operationId":"createHook","requestBody":{"required":true,"content":{"application/json":{"schema":{
      "type":"object","required":["url","events","name"],
      "properties":{"name":{"type":"string"},"url":{"type":"string"},"events":{"type":"array","items":{"type":"string"}},"token":{"type":"string"}}}}}}},
    "patch":{"operationId":"patchHook","requestBody":{"content":{"application/json":{"schema":{
      "type":"object","properties":{"name":{"type":"string"},"url":{"type":"string"}}}}}}}},
  "/orgs/{org}":{"put":{"operationId":"putOrg","parameters":[
      {"name":"org","in":"path","required":true,"schema":{"type":"string"}},
      {"name":"mode","in":"query","schema":{"type":"string"}}],
    "requestBody":{"content":{"application/json":{"schema":{
      "type":"object","required":["org","mode"],"properties":{"org":{"type":"string"},"mode":{"type":"string"},"name":{"type":"string"}}}}}}}}}}`

// Property: --url never sends the token to what was meant for a body field.
// Every generated operation whose body has a field the CLI gives no flag.
func TestSECURITY_CLIBodyFieldIsNotTheServer(t *testing.T) {
	bin := buildOAPets(t, oaTempModule(t), unflaggedDoc)
	var sent []string
	answer := func(who string) *oaRecorder {
		return newOARecorder(t, "Authorization", func(_ http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			sent = append(sent, strings.TrimSpace(who+" "+r.Method+" "+string(body)))
		})
	}
	home, other := answer("home"), answer("other")
	for _, tc := range []struct {
		name, args, says, want string
	}{
		{"url for the body", "create-hook --name a --url OTHER/hook", "--url", ""},
		{"url for an optional body field", "patch-hook --name a --url OTHER/hook", "--url", ""},
		{"url alone", "patch-hook --url OTHER/hook", "--url", ""},
		{"required fields without a flag", "create-hook --name a", `"events", "url"`, ""},
		{"a required field named like a parameter", "put-org --org o --name a", `"mode"`, ""},
		{"the whole body as JSON", `create-hook --json {"name":"a","url":"u","events":["e"]}`, "", `home POST {"name":"a","url":"u","events":["e"]}`},
		{"JSON to a named server", `create-hook --url OTHER --json {"name":"a"}`, "", `other POST {"name":"a"}`},
		{"an optional field left out", "patch-hook --name a", "", `home PATCH {"name":"a"}`},
		{"no body at all", "put-org --org o", "", "home PUT"},
		{"required in answers only", "create-pet --name rex", "", `home POST {"name":"rex"}`},
		{"help", "create-hook --help", `"events", "token", "url"`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent = nil
			cmd := exec.Command(bin, strings.Fields(strings.ReplaceAll(tc.args, "OTHER", other.URL))...)
			cmd.Env = oaCLIEnv(t, "PETS_TOKEN=secret", "PETS_URL="+home.URL)
			out, err := cmd.CombinedOutput()
			if got := strings.Join(sent, "\n"); got != tc.want {
				t.Errorf("sent %q, want %q\n%s", got, tc.want, out)
			}
			if refused := err != nil; refused != (tc.want == "" && tc.name != "help") || !strings.Contains(string(out), tc.says) {
				t.Errorf("ended with %v, want it to say %s:\n%s", err, tc.says, out)
			}
		})
	}
}
