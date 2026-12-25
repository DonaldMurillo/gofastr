package appgen

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/core/yaml"
	"golang.org/x/net/http/httpguts"
)

func runGenerateCLIFromOpenAPI(opts CliOptions) {
	doc, err := loadOpenAPIDoc(opts.FromOpenAPI)
	if err != nil {
		exitFail(opts.json, fmt.Errorf("read OpenAPI document: %s", textsafe.ScrubControlBytes(err.Error())))
		return
	}
	abs, importBase, err := resolveModuleImportBase(".")
	if exitOnErr(opts.json, err) {
		return
	}
	if importBase == "" {
		exitFail(opts.json, fmt.Errorf("no enclosing go.mod: the generated CLI's internal client package needs a module path"))
		return
	}
	if opts.Binary == "" {
		opts.Binary = strings.ToLower(filepath.Base(abs))
	}
	if opts.OutDir == "" {
		opts.OutDir = filepath.ToSlash(filepath.Join("cmd", opts.Binary))
	}
	clientImport := importBase + "/" + filepath.ToSlash(opts.OutDir) + "/internal/client"

	spec, err := BuildOpenAPICLISpec(doc, opts, clientImport)
	if err != nil {
		if opts.json {
			printGeneratedErrorsJSON(err)
			cli.OsExit(1)
			return
		}
		exitFail(opts.json, fmt.Errorf("%s", textsafe.ScrubControlBytes(err.Error())))
		return
	}
	emitCLIFiles(opts, spec)
}

type cliOpParam struct {
	Name     string
	Flag     string
	GoType   string
	Required bool
	Repeated bool
	Joined   bool
	In       string
	// Description is the spec's description folded to one line; it
	// leads the flag's usage text.
	Description string
}

type cliOpBodyField struct {
	Wire     string
	Flag     string
	GoType   string
	Required bool
}

type cliOp struct {
	ID           string
	GoName       string
	Command      string
	Summary      string
	Method       string
	PathTemplate string
	PathParams   []cliOpParam
	QueryParams  []cliOpParam
	HeaderParams []cliOpParam
	// BodyKind: "" (none), "json" (object with field flags + --json),
	// "raw" (--json only), "binary" (--file).
	BodyKind   string
	BodyFields []cliOpBodyField
	// NoFlagFields are the body fields only --json can set.
	NoFlagFields    []cliOpBodyField
	Download        bool
	BodyContentType string
	// BodyRequired mirrors requestBody.required: the runner refuses to
	// send nothing.
	BodyRequired bool
	// AuthHeader and AuthPrefix carry the token for an operation whose
	// own security names another scheme than the client's default; both
	// empty sends it the default way.
	AuthHeader, AuthPrefix string
	node                   map[string]any
}

func loadOpenAPIDoc(src string) (map[string]any, error) {
	data, err := readOpenAPISource(src)
	if err != nil {
		return nil, err
	}
	return decodeOpenAPIDoc(data, src)
}

func readOpenAPISource(src string) ([]byte, error) {
	var data []byte
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		fetcher := &http.Client{Timeout: 30 * time.Second}
		resp, err := fetcher.Get(src)
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", src, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch %s: HTTP %d", src, resp.StatusCode)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", src, err)
		}
	} else {
		var err error
		data, err = os.ReadFile(src)
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func decodeOpenAPIDoc(data []byte, src string) (map[string]any, error) {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "{") {
		var doc map[string]any
		//gofastr:allow(floatnum) the generator reads shapes, strings and booleans; numeric keywords are never emitted
		if err := json.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("parse %s as JSON: %w", src, err)
		}
		return doc, nil
	}
	node, err := yaml.Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("parse %s as YAML: %w", src, err)
	}
	doc, ok := yamlToAny(node).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("parse %s: the document root must be a mapping", src)
	}
	return doc, nil
}

func yamlToAny(n *yaml.Node) any {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.Map:
		out := make(map[string]any, len(n.Map))
		for k, v := range n.Map {
			out[k] = yamlToAny(v)
		}
		return out
	case yaml.List:
		out := make([]any, 0, len(n.List))
		for _, v := range n.List {
			out = append(out, yamlToAny(v))
		}
		return out
	default:
		if i, ok := n.Value.(int); ok {
			return float64(i)
		}
		if i, ok := n.Value.(int64); ok {
			return float64(i)
		}
		return n.Value
	}
}

func oaResolve(root, node map[string]any) (map[string]any, error) {
	return oaResolveIn(root, node, map[string]bool{})
}

func oaCollectUnions(node, dst map[string]any) {
	for _, union := range []string{"oneOf", "anyOf"} {
		if value, present := node[union]; present {
			dst[union] = value
		}
	}
}

func oaFollowRef(root, node map[string]any, raw any, active map[string]bool) (map[string]any, string, error) {
	ref, ok := raw.(string)
	if !ok {
		return nil, "", fmt.Errorf("$ref: want a string, got %T", raw)
	}
	if active[ref] {
		return nil, "", fmt.Errorf("$ref cycle through %q", ref)
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil, "", fmt.Errorf("external $ref %q is not supported (local #/... refs only)", ref)
	}
	cur := any(root)
	for _, seg := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, "", fmt.Errorf("$ref %q: segment %q not found", ref, seg)
		}
		cur, ok = m[seg]
		if !ok {
			return nil, "", fmt.Errorf("$ref %q: segment %q not found", ref, seg)
		}
	}
	target, ok := cur.(map[string]any)
	if !ok {
		return nil, "", fmt.Errorf("$ref %q does not resolve to an object", ref)
	}
	active[ref] = true
	resolved, err := oaResolveIn(root, target, active)
	if err != nil {
		delete(active, ref)
		return nil, "", err
	}
	out := maps.Clone(resolved)
	for key, value := range node {
		if key != "$ref" {
			out[key] = value
		}
	}
	return out, ref, nil
}

type oaAllOfAcc struct {
	props      map[string]any
	required   []any
	typed      []map[string]any
	additional bool
}

func (a *oaAllOfAcc) apply(pm, unions map[string]any) {
	oaCollectUnions(pm, unions)
	if _, has := pm["type"]; has {
		a.typed = append(a.typed, pm)
	}
	if pp, ok := pm["properties"].(map[string]any); ok {
		maps.Copy(a.props, pp)
	}
	if rq, ok := pm["required"].([]any); ok {
		a.required = append(a.required, rq...)
	}
	a.additional = a.additional || oaAllowsAdditionalProperties(pm)
}

func oaMergeAllOf(root, node map[string]any, raw any, active map[string]bool, unions map[string]any) (map[string]any, error) {
	parts, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("allOf: want a list, got %T", raw)
	}
	own := maps.Clone(node)
	delete(own, "allOf")
	acc := oaAllOfAcc{props: map[string]any{}}
	for _, p := range append(parts, any(own)) {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		pm, err := oaResolveIn(root, pm, active)
		if err != nil {
			return nil, err
		}
		acc.apply(pm, unions)
	}
	if len(acc.props) == 0 && len(acc.typed) > 0 && acc.typed[0]["type"] != "object" &&
		!slices.ContainsFunc(acc.typed, func(m map[string]any) bool { return fmt.Sprint(m["type"]) != fmt.Sprint(acc.typed[0]["type"]) }) {
		return acc.typed[0], nil
	}
	merged := map[string]any{"type": "object", "properties": acc.props}
	if len(acc.required) > 0 {
		merged["required"] = acc.required
	}
	if acc.additional {
		merged["additionalProperties"] = true
	}
	return merged, nil
}

func oaResolveUnions(root, node, unions map[string]any, active map[string]bool) map[string]any {
	out := maps.Clone(node)
	maps.Copy(out, unions)
	for union, raw := range unions {
		branches, ok := raw.([]any)
		if !ok {
			continue
		}
		resolved := slices.Clone(branches)
		for index, branch := range branches {
			if member, ok := branch.(map[string]any); ok {
				if value, err := oaResolveIn(root, member, active); err == nil {
					resolved[index] = value
				}
			}
		}
		out[union] = resolved
	}
	return out
}

func oaResolveIn(root, node map[string]any, active map[string]bool) (map[string]any, error) {
	unions := map[string]any{}
	if raw, has := node["$ref"]; has {
		var ref string
		var err error
		if node, ref, err = oaFollowRef(root, node, raw, active); err != nil {
			return nil, err
		}
		defer delete(active, ref)
	}
	oaCollectUnions(node, unions)
	if raw, has := node["allOf"]; has {
		var err error
		if node, err = oaMergeAllOf(root, node, raw, active, unions); err != nil {
			return nil, err
		}
	}
	if len(unions) > 0 {
		node = oaResolveUnions(root, node, unions, active)
	}
	return node, nil
}

func oaAllowsAdditionalProperties(schema map[string]any) bool {
	switch extra := schema["additionalProperties"].(type) {
	case bool:
		return extra
	case map[string]any:
		return true
	default:
		return false
	}
}

func oaParamJoined(pm map[string]any, name, in string, repeated bool) (bool, error) {
	style, want := "simple", "simple"
	if in == "query" {
		style, want = "form", "form"
	}
	if v, set := pm["style"]; set {
		s, isString := v.(string)
		if !isString {
			return false, fmt.Errorf("parameter %q: style is not a string", name)
		}
		style = s
	}
	if style != want {
		return false, fmt.Errorf("parameter %q: style %q in %s is not one the CLI sends (%s only)", name, style, in, want)
	}
	explode := style == "form"
	if v, set := pm["explode"]; set {
		b, isBool := v.(bool)
		if !isBool {
			return false, fmt.Errorf("parameter %q: explode is not a boolean", name)
		}
		explode = b
	}
	return in == "query" && repeated && !explode, nil
}

// oaSchemaTypeName extracts the single non-null JSON Schema type from s["type"]
// (either a string or a 3.1 type array). Returns ok=false for ambiguous or
// null-only type arrays.
func oaSchemaTypeName(s map[string]any) (string, bool) {
	if t, ok := s["type"].(string); ok {
		return t, true
	}
	list, isList := s["type"].([]any)
	if !isList {
		return "", true
	}
	var types []string
	for _, e := range list {
		if name, _ := e.(string); name != "null" {
			types = append(types, name)
		}
	}
	if len(types) != 1 || types[0] == "" {
		return "", false
	}
	return types[0], true
}

func oaUnionScalarBranch(raw any) (map[string]any, bool) {
	branches, valid := raw.([]any)
	if !valid {
		return nil, false
	}
	var nonNull map[string]any
	for _, branch := range branches {
		member, valid := branch.(map[string]any)
		if !valid {
			return nil, false
		}
		if member["type"] == "null" {
			continue
		}
		if nonNull != nil {
			return nil, false
		}
		nonNull = member
	}
	return nonNull, nonNull != nil
}

func oaUnionGoType(schema map[string]any) (goType string, hasUnion, ok bool) {
	for _, union := range []string{"oneOf", "anyOf"} {
		raw, present := schema[union]
		if !present {
			continue
		}
		hasUnion = true
		nonNull, valid := oaUnionScalarBranch(raw)
		if !valid {
			return "", true, false
		}
		valueType, valueRepeated, valid := oaGoType(nonNull)
		if !valid || valueRepeated || (goType != "" && goType != valueType) {
			return "", true, false
		}
		goType = valueType
	}
	return goType, hasUnion, true
}

var oaScalarGoTypes = map[string]string{
	"":        "string",
	"string":  "string",
	"integer": "int",
	"number":  "float64",
	"boolean": "bool",
}

func oaGoType(schema map[string]any) (goType string, repeated, ok bool) {
	if _, unresolved := schema["$ref"]; unresolved {
		return "", false, false
	}
	if uType, hasUnion, valid := oaUnionGoType(schema); hasUnion {
		return uType, false, valid && uType != ""
	}
	t, valid := oaSchemaTypeName(schema)
	if !valid {
		return "", false, false
	}
	if gt, found := oaScalarGoTypes[t]; found {
		return gt, false, true
	}
	if t != "array" {
		return "", false, false
	}
	items, _ := schema["items"].(map[string]any)
	if items == nil {
		return "", false, false
	}
	gt, rep, ok := oaGoType(items)
	return gt, true, ok && !rep
}

func oaKebab(s string) string {
	runes := []rune(s)
	var out []rune
	for i, r := range runes {
		switch {
		case r == '_' || r == ' ' || r == '.' || r == '[':
			out = append(out, '-')
		case r == ']':
		case unicode.IsUpper(r):
			if i > 0 && len(out) > 0 && out[len(out)-1] != '-' {
				prev := runes[i-1]
				nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || unicode.IsUpper(prev) && nextLower {
					out = append(out, '-')
				}
			}
			out = append(out, unicode.ToLower(r))
		default:
			out = append(out, r)
		}
	}
	return strings.Trim(string(out), "-")
}

func oaGoName(s string) string {
	var sb strings.Builder
	up := true
	for _, r := range s {
		if r == '-' || r == '_' || r == ' ' || r == '.' {
			up = true
			continue
		}
		if up {
			sb.WriteRune(unicode.ToUpper(r))
			up = false
		} else {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

var oaReservedCommands = map[string]bool{"login": true, "logout": true, "help": true, "version": true}

var oaReservedFlags = map[string]bool{
	"url": true, "token": true, "o": true, "json": true, "file": true,
	"help": true, "h": true, "with-token": true,
}

func oaValidIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func oaValidFlag(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
		case r == '-':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

var oaMethods = []string{"get", "put", "post", "delete", "patch", "head", "options"}

// BuildOpenAPICLISpec derives the cliSpec for --from-openapi mode.
// clientImport is the module path of the generated internal client.
func BuildOpenAPICLISpec(doc map[string]any, opts CliOptions, clientImport string) (cliSpec, error) {
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		return cliSpec{}, fmt.Errorf("--binary must not be empty")
	}
	if strings.ContainsFunc(binary, isControlByte) {
		return cliSpec{}, fmt.Errorf("%q contains a control character: it is interpolated into generated source", binary)
	}
	spec, err := buildOpenAPIModel(doc, oaModelOptions{
		Source: opts.FromOpenAPI, APIPrefix: opts.ApiPrefix, APIPrefixSet: opts.apiPrefixSet, CLI: true,
	})
	if err != nil {
		return spec, err
	}
	for i := range spec.Ops {
		op := &spec.Ops[i]
		if err = oaCheckBodyFields(doc, op); err != nil {
			return spec, err
		}
		answer, _, _, _ := oaResponse(doc, op.node)
		op.Download = answer == "binary"
	}
	spec.Binary = binary
	spec.EnvPrefix = CLIEnvPrefix(binary)
	spec.ClientImport = clientImport
	spec.SelfClient = true
	return spec, nil
}

func oaCheckBodyFields(doc map[string]any, op *cliOp) error {
	if op.BodyKind != "json" {
		return nil
	}
	schema, err := oaRequestSchema(doc, op.node)
	if err != nil {
		return err
	}
	if schema, err = oaResolve(doc, orEmpty(schema)); err != nil {
		return err
	}
	props, _ := schema["properties"].(map[string]any)
	names, _ := schema["required"].([]any)
	for _, name := range slices.Sorted(maps.Keys(props)) {
		prop, _ := props[name].(map[string]any)
		if prop, err = oaResolve(doc, orEmpty(prop)); err != nil {
			return err
		}
		required := prop["readOnly"] != true && slices.Contains(names, any(name))
		if i := slices.IndexFunc(op.BodyFields, func(f cliOpBodyField) bool { return f.Wire == name }); i >= 0 {
			op.BodyFields[i].Required = required
		} else if !slices.ContainsFunc(op.PathParams, func(p cliOpParam) bool { return p.Name == name }) {
			op.NoFlagFields = append(op.NoFlagFields, cliOpBodyField{Wire: name, Flag: oaKebab(name), Required: required})
		}
	}
	return nil
}

type oaModelOptions struct {
	Source       string
	APIPrefix    string
	APIPrefixSet bool
	CLI          bool
}

func buildOpenAPIModel(doc map[string]any, o oaModelOptions) (cliSpec, error) {
	if err := oaCheckDocHeader(doc, o); err != nil {
		return cliSpec{}, err
	}
	spec := cliSpec{TokenHeader: "Authorization", TokenPrefix: "Bearer "}
	if err := oaApplyServerDefaults(doc, o, &spec); err != nil {
		return cliSpec{}, err
	}
	if err := oaSecurity(doc, &spec); err != nil {
		return spec, err
	}
	paths, _ := doc["paths"].(map[string]any)
	if len(paths) == 0 {
		return spec, fmt.Errorf("the OpenAPI document has no paths")
	}
	seen, goSeen := map[string]string{}, map[string]string{}
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if err := oaAddPathOps(doc, p, paths[p], o, &spec, seen, goSeen); err != nil {
			return spec, err
		}
	}
	sort.Slice(spec.Ops, func(i, j int) bool { return spec.Ops[i].Command < spec.Ops[j].Command })
	return spec, nil
}

func oaCheckDocHeader(doc map[string]any, o oaModelOptions) error {
	if v, set := doc["swagger"]; set {
		return fmt.Errorf("the document is Swagger %q; --from-openapi reads OpenAPI 3 (convert it first)", fmt.Sprint(v))
	}
	if v, set := doc["openapi"]; set {
		if s, _ := v.(string); !strings.HasPrefix(s, "3.") {
			return fmt.Errorf("the document is openapi %q; --from-openapi reads OpenAPI 3", fmt.Sprint(v))
		}
	}
	if strings.ContainsFunc(o.Source, isControlByte) {
		return fmt.Errorf("%q contains a control character: it is interpolated into generated source", o.Source)
	}
	return nil
}

func oaApplyServerDefaults(doc map[string]any, o oaModelOptions, spec *cliSpec) error {
	if servers, ok := doc["servers"].([]any); ok && len(servers) > 0 {
		if s0, ok := servers[0].(map[string]any); ok {
			if u, ok := s0["url"].(string); ok && !strings.Contains(u, "{") {
				if err := oaApplyServerURL(u, spec); err != nil {
					return err
				}
			}
		}
	}
	if o.APIPrefixSet {
		spec.APIPrefix = apiMountPrefix(o.APIPrefix)
		if strings.ContainsFunc(o.APIPrefix, isControlByte) {
			return fmt.Errorf("--api-prefix must not contain control characters: %q", o.APIPrefix)
		}
	}
	return nil
}

func oaApplyServerURL(u string, spec *cliSpec) error {
	if strings.ContainsFunc(u, isControlByte) {
		return fmt.Errorf("servers[0].url %q contains a control character: its path is joined into every request URL", u)
	}
	pu, err := url.Parse(u)
	if err != nil {
		return nil
	}
	switch {
	case (pu.Scheme == "http" || pu.Scheme == "https") && pu.Host != "":
		spec.DefaultURL = pu.Scheme + "://" + pu.Host
		spec.APIPrefix = apiMountPrefix(pu.EscapedPath())
	case pu.Scheme == "" && pu.Host == "":
		spec.APIPrefix = apiMountPrefix(pu.EscapedPath())
	}
	return nil
}

func oaAddPathOps(doc map[string]any, path string, raw any, o oaModelOptions, spec *cliSpec, seen, goSeen map[string]string) error {
	item, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("path %s: want an object, got %T", path, raw)
	}
	item, err := oaResolve(doc, item)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	baseParams, _ := item["parameters"].([]any)
	for _, m := range oaMethods {
		v, present := item[m]
		if !present {
			continue
		}
		if err := oaAddOneOp(doc, path, m, v, baseParams, o, spec, seen, goSeen); err != nil {
			return err
		}
	}
	return nil
}

func oaAddOneOp(doc map[string]any, path, method string, raw any, baseParams []any, o oaModelOptions, spec *cliSpec, seen, goSeen map[string]string) error {
	upper := strings.ToUpper(method)
	opNode, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%s %s: want an object, got %T", upper, path, raw)
	}
	where := upper + " " + path
	op, err := oaBuildOp(doc, opNode, baseParams, upper, path, o.CLI)
	if err == nil {
		err = oaOpAuth(doc, opNode, *spec, &op)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if prev, dup := seen[op.Command]; dup {
		return fmt.Errorf("%s: operationId %q maps to command %q, already used by %s; operationIds must be unique (no auto-renaming)", where, op.ID, op.Command, prev)
	}
	if o.CLI && oaReservedCommands[op.Command] {
		return fmt.Errorf("%s: operationId %q maps to reserved command %q; rename the operation", where, op.ID, op.Command)
	}
	if prev, dup := goSeen[op.GoName]; dup {
		return fmt.Errorf("%s: operationId %q and %s both derive the Go name %s, and the generated code would declare it twice; rename one operation", where, op.ID, prev, op.GoName)
	}
	seen[op.Command] = where
	goSeen[op.GoName] = fmt.Sprintf("operationId %q (%s)", op.ID, where)
	spec.Ops = append(spec.Ops, op)
	return nil
}

func oaSecurity(doc map[string]any, spec *cliSpec) error {
	comps, _ := doc["components"].(map[string]any)
	schemes, _ := comps["securitySchemes"].(map[string]any)
	if len(schemes) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(schemes))
	var unsupported []string
	for _, n := range names {
		s, ok := schemes[n].(map[string]any)
		if !ok {
			return fmt.Errorf("securityScheme %s: want an object, got %T", n, schemes[n])
		}
		if !oaSchemeSupported(s) {
			typ, _ := s["type"].(string)
			unsupported = append(unsupported, n+" ("+typ+")")
		}
	}
	if len(unsupported) == len(names) {
		return fmt.Errorf("no supported security scheme: found %s; supported are http bearer and apiKey in header", strings.Join(unsupported, ", "))
	}
	if n, ok := oaRequiredScheme(doc["security"], schemes); ok {
		header, prefix, err := oaSchemeHeader(n, schemes[n].(map[string]any))
		spec.TokenHeader, spec.TokenPrefix = header, prefix
		return err
	}
	for _, n := range names {
		if s := schemes[n].(map[string]any); oaSchemeSupported(s) {
			header, prefix, err := oaSchemeHeader(n, s)
			spec.TokenHeader, spec.TokenPrefix = header, prefix
			return err
		}
	}
	return nil
}

func oaSchemeSupported(s map[string]any) bool {
	typ, _ := s["type"].(string)
	return typ == "http" && strings.EqualFold(fmt.Sprint(s["scheme"]), "bearer") ||
		typ == "apiKey" && s["in"] == "header"
}

func oaSchemeHeader(n string, s map[string]any) (header, prefix string, err error) {
	if s["type"] == "http" {
		return "Authorization", "Bearer ", nil
	}
	name, _ := s["name"].(string)
	if !httpguts.ValidHeaderFieldName(name) {
		return "", "", fmt.Errorf("apiKey security scheme %q needs a plain header name, got %q", n, name)
	}
	return name, "", nil
}

func oaRequiredScheme(security any, schemes map[string]any) (string, bool) {
	reqs, _ := security.([]any)
	for _, r := range reqs {
		alt, _ := r.(map[string]any)
		if len(alt) != 1 {
			continue
		}
		for n := range alt {
			if s, ok := schemes[n].(map[string]any); ok && oaSchemeSupported(s) {
				return n, true
			}
		}
	}
	return "", false
}

func oaOpAuth(doc, opNode map[string]any, spec cliSpec, op *cliOp) error {
	comps, _ := doc["components"].(map[string]any)
	schemes, _ := comps["securitySchemes"].(map[string]any)
	n, ok := oaRequiredScheme(opNode["security"], schemes)
	if !ok {
		return nil
	}
	header, prefix, err := oaSchemeHeader(n, schemes[n].(map[string]any))
	if err != nil {
		return err
	}
	if header != spec.TokenHeader || prefix != spec.TokenPrefix {
		op.AuthHeader, op.AuthPrefix = header, prefix
	}
	return nil
}

type oaOpBuilder struct {
	root, opNode map[string]any
	method, path string
	cli          bool
	op           cliOp
	flagSeen     map[string]string
}

func oaBuildOp(root, opNode map[string]any, baseParams []any, method, path string, cli bool) (cliOp, error) {
	id, _ := opNode["operationId"].(string)
	if id == "" {
		return cliOp{}, fmt.Errorf("missing operationId; every operation needs one (no auto-naming)")
	}
	b := &oaOpBuilder{
		root: root, opNode: opNode, method: method, path: path, cli: cli,
		flagSeen: map[string]string{},
		op: cliOp{
			ID: id, GoName: oaGoName(id), Command: oaKebab(id),
			Method: method, PathTemplate: path, node: opNode,
		},
	}
	if err := b.initSummary(); err != nil {
		return b.op, err
	}
	if err := b.parseParams(baseParams); err != nil {
		return b.op, err
	}
	if err := b.verifyPlaceholders(); err != nil {
		return b.op, err
	}
	if err := b.parseRequestBody(); err != nil {
		return b.op, err
	}
	return b.op, nil
}

func (b *oaOpBuilder) initSummary() error {
	if !oaValidIdent(b.op.GoName) || !oaValidFlag(b.op.Command) {
		return fmt.Errorf("operationId %q does not derive a usable %s name (letters, digits, - and _ only, not digit-led); rename the operation", b.op.ID, oaWord(b.cli, "command", "method"))
	}
	summary := b.method + " " + b.path
	if s, ok := b.opNode["summary"].(string); ok && s != "" {
		summary = s
	}
	if b.cli && strings.ContainsFunc(summary, func(r rune) bool {
		return (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || textsafe.IsC1(r)
	}) {
		return fmt.Errorf("operation %q has a summary carrying terminal-control bytes (ESC, CR, BEL or another C0/DEL, or the 8-bit C1 forms U+0080–U+009F): summaries are printed verbatim in the generated CLI's help output. Remove them from the spec", b.op.ID)
	}
	b.op.Summary = summary
	return nil
}

func (b *oaOpBuilder) claimFlag(flag, owner string) error {
	if !b.cli {
		return nil
	}
	if !oaValidFlag(flag) {
		return fmt.Errorf("%s derives flag --%s, which is not a usable flag name (lowercase letters, digits, dashes); rename it in the spec (no auto-renaming)", owner, flag)
	}
	if oaReservedFlags[flag] {
		return fmt.Errorf("%s derives flag --%s, which the CLI reserves; rename it in the spec (no auto-renaming)", owner, flag)
	}
	if prev, dup := b.flagSeen[flag]; dup {
		return fmt.Errorf("%s derives flag --%s, already taken by %s (no auto-renaming)", owner, flag, prev)
	}
	b.flagSeen[flag] = owner
	return nil
}

func (b *oaOpBuilder) parseParams(baseParams []any) error {
	params, err := b.collectParams(baseParams)
	if err != nil {
		return err
	}
	for _, pm := range params {
		if err := b.addParam(pm); err != nil {
			return err
		}
	}
	return nil
}

func (b *oaOpBuilder) collectParams(baseParams []any) ([]map[string]any, error) {
	var params []map[string]any
	at := map[[2]string]int{}
	for _, raw := range baseParams {
		pm, err := b.resolveParamEntry(raw)
		if err != nil {
			return nil, err
		}
		if pm == nil {
			continue
		}
		at[oaParamKey(pm)] = len(params)
		params = append(params, pm)
	}
	own, _ := b.opNode["parameters"].([]any)
	for _, raw := range own {
		pm, err := b.resolveParamEntry(raw)
		if err != nil {
			return nil, err
		}
		if pm == nil {
			continue
		}
		key := oaParamKey(pm)
		if i, ok := at[key]; ok {
			params[i] = pm
			delete(at, key)
			continue
		}
		params = append(params, pm)
	}
	return params, nil
}

func (b *oaOpBuilder) resolveParamEntry(raw any) (map[string]any, error) {
	pm, ok := raw.(map[string]any)
	if !ok {
		return nil, nil
	}
	return oaResolve(b.root, pm)
}

func oaParamKey(pm map[string]any) [2]string {
	name, _ := pm["name"].(string)
	in, _ := pm["in"].(string)
	return [2]string{name, in}
}

func (b *oaOpBuilder) resolveParamSchema(pm map[string]any, name, in string) (goType string, repeated bool, err error) {
	schema, _ := pm["schema"].(map[string]any)
	if schema != nil {
		if schema, err = oaResolve(b.root, schema); err != nil {
			return "", false, err
		}
	}
	goType, repeated, ok := oaGoType(orEmpty(schema))
	if !ok {
		for _, union := range []string{"oneOf", "anyOf"} {
			if _, present := schema[union]; present {
				return "", false, fmt.Errorf("parameter %q has an unsupported %s union; only one non-null scalar branch %s", name, union, oaWord(b.cli, "maps to a flag", "is a parameter value"))
			}
		}
		return "", false, fmt.Errorf("parameter %q has a non-scalar schema; only scalars and arrays of strings %s", name, oaWord(b.cli, "map to flags", "are sent as parameters"))
	}
	if repeated && in == "path" {
		return "", false, fmt.Errorf("path parameter %q is an array; a path segment is one value", name)
	}
	if repeated && goType != "string" {
		return "", false, fmt.Errorf("parameter %q is an array of %s; only arrays of strings %s", name, goType, oaWord(b.cli, "map to repeatable flags", "are sent as repeated parameters"))
	}
	return goType, repeated, nil
}

func (b *oaOpBuilder) addParam(pm map[string]any) error {
	name, _ := pm["name"].(string)
	in, _ := pm["in"].(string)
	if name == "" {
		return nil
	}
	if in == "cookie" {
		return fmt.Errorf("cookie parameter %q is not supported", name)
	}
	if in != "path" && in != "query" && in != "header" {
		return fmt.Errorf("parameter %q has in %q; %s sends path, query or header parameters", name, in, oaWord(b.cli, "the CLI", "the SDK"))
	}
	goType, repeated, err := b.resolveParamSchema(pm, name, in)
	if err != nil {
		return err
	}
	joined, err := oaParamJoined(pm, name, in, repeated)
	if err != nil {
		return err
	}
	required, _ := pm["required"].(bool)
	desc, _ := pm["description"].(string)
	desc = strings.Join(strings.Fields(desc), " ")
	if b.cli && strings.ContainsFunc(desc, func(r rune) bool { return isControlByte(r) || textsafe.IsC1(r) }) {
		return fmt.Errorf("parameter %q has a description carrying terminal-control bytes: descriptions are printed verbatim in the generated CLI's help output. Remove them from the spec", name)
	}
	cp := cliOpParam{
		Name: name, Flag: oaKebab(name), GoType: goType,
		Required: required || in == "path", Repeated: repeated, Joined: joined, In: in,
		Description: desc,
	}
	if err := b.claimFlag(cp.Flag, "parameter "+name); err != nil {
		return err
	}
	switch in {
	case "path":
		b.op.PathParams = append(b.op.PathParams, cp)
	case "query":
		b.op.QueryParams = append(b.op.QueryParams, cp)
	case "header":
		if !httpguts.ValidHeaderFieldName(name) {
			return fmt.Errorf("header parameter %q is not a plain header name", name)
		}
		b.op.HeaderParams = append(b.op.HeaderParams, cp)
	}
	return nil
}

func (b *oaOpBuilder) verifyPlaceholders() error {
	placeholders := map[string]bool{}
	for rest := b.path; ; {
		open := strings.Index(rest, "{")
		if open < 0 {
			break
		}
		closing := strings.Index(rest[open:], "}")
		if closing < 0 {
			return fmt.Errorf("path template %q has an unclosed '{'", b.path)
		}
		placeholders[rest[open+1:open+closing]] = true
		rest = rest[open+closing+1:]
	}
	for _, p := range b.op.PathParams {
		if !placeholders[p.Name] {
			return fmt.Errorf("path parameter %q has no {%s} placeholder in %q", p.Name, p.Name, b.path)
		}
		delete(placeholders, p.Name)
	}
	for ph := range placeholders {
		return fmt.Errorf("path template %q has placeholder {%s} with no declared path parameter", b.path, ph)
	}
	return nil
}

func (b *oaOpBuilder) parseRequestBody() error {
	bodyNode, has := b.opNode["requestBody"]
	if !has {
		return nil
	}
	body, ok := bodyNode.(map[string]any)
	if !ok {
		return fmt.Errorf("operation %s %s: requestBody must be an object, got %T", strings.ToUpper(b.method), b.path, bodyNode)
	}
	body, err := oaResolve(b.root, body)
	if err != nil {
		return err
	}
	if v, set := body["required"]; set {
		if b.op.BodyRequired, ok = v.(bool); !ok {
			return fmt.Errorf("operation %s %s: requestBody.required must be a boolean, got %T", strings.ToUpper(b.method), b.path, v)
		}
	}
	var content map[string]any
	if v, set := body["content"]; set {
		if content, ok = v.(map[string]any); !ok {
			return fmt.Errorf("operation %s %s: requestBody.content must be an object, got %T", strings.ToUpper(b.method), b.path, v)
		}
	}
	if jsonMedia, ok := content["application/json"].(map[string]any); ok {
		return b.parseJSONBody(jsonMedia)
	}
	return b.parseBinaryBody(content)
}

func (b *oaOpBuilder) parseJSONBody(jsonMedia map[string]any) error {
	schema, _ := jsonMedia["schema"].(map[string]any)
	if schema != nil {
		var err error
		if schema, err = oaResolve(b.root, schema); err != nil {
			return err
		}
	}
	b.op.BodyKind = "raw"
	b.op.BodyContentType = "application/json"
	s := orEmpty(schema)
	if t, _ := s["type"].(string); t != "object" && s["properties"] == nil {
		return nil
	}
	b.op.BodyKind = "json"
	props, _ := s["properties"].(map[string]any)
	requiredSet := oaRequiredSet(s["required"])
	for _, n := range slices.Sorted(maps.Keys(props)) {
		if err := b.addJSONBodyField(n, props[n], requiredSet[n]); err != nil {
			return err
		}
	}
	return nil
}

func oaRequiredSet(raw any) map[string]bool {
	out := map[string]bool{}
	rq, _ := raw.([]any)
	for _, r := range rq {
		if rs, ok := r.(string); ok {
			out[rs] = true
		}
	}
	return out
}

func (b *oaOpBuilder) addJSONBodyField(name string, raw any, required bool) error {
	var ps map[string]any
	if m, ok := raw.(map[string]any); ok {
		ps = m
	}
	ps, err := oaResolve(b.root, orEmpty(ps))
	if err != nil {
		return err
	}
	goType, repeated, ok := oaGoType(ps)
	if !ok || repeated {
		return nil
	}
	if slices.ContainsFunc(b.op.PathParams, func(p cliOpParam) bool { return p.Name == name }) {
		return nil
	}
	f := cliOpBodyField{Wire: name, Flag: oaKebab(name), GoType: goType, Required: required}
	if _, taken := b.flagSeen[f.Flag]; taken || !oaValidFlag(f.Flag) || oaReservedFlags[f.Flag] {
		return nil
	}
	b.flagSeen[f.Flag] = "body field " + name
	b.op.BodyFields = append(b.op.BodyFields, f)
	return nil
}

func (b *oaOpBuilder) parseBinaryBody(content map[string]any) error {
	types := slices.Sorted(maps.Keys(content))
	if i := slices.Index(types, "application/octet-stream"); i > 0 {
		copy(types[1:i+1], types[:i])
		types[0] = "application/octet-stream"
	}
	for _, ct := range types {
		ok, err := b.tryBinaryContentType(ct, content[ct])
		if err != nil || ok {
			return err
		}
	}
	if b.op.BodyKind == "" && len(content) > 0 {
		return fmt.Errorf("request body offers %s; %s", strings.Join(slices.Sorted(maps.Keys(content)), ", "), oaWord(b.cli,
			"supported are application/json and binary (application/octet-stream / format: binary)",
			"the SDK sends application/json and binary (application/octet-stream / format: binary) bodies"))
	}
	return nil
}

func (b *oaOpBuilder) tryBinaryContentType(ct string, raw any) (bool, error) {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	if strings.HasPrefix(base, "multipart/") || base == "application/x-www-form-urlencoded" {
		return false, nil
	}
	var mm map[string]any
	if m, ok := raw.(map[string]any); ok {
		mm = m
	}
	schema, _ := orEmpty(mm)["schema"].(map[string]any)
	schema, err := oaResolve(b.root, orEmpty(schema))
	if err != nil {
		return false, err
	}
	format, _ := orEmpty(schema)["format"].(string)
	if ct != "application/octet-stream" && format != "binary" {
		return false, nil
	}
	if strings.ContainsFunc(ct, func(r rune) bool { return isControlByte(r) || textsafe.IsC1(r) }) {
		return false, fmt.Errorf("request body content type %q carries control bytes: it is %s. Remove them from the spec", ct, oaWord(b.cli, "printed in the generated CLI's help output and sent as a header", "sent as a header"))
	}
	if _, _, err := mime.ParseMediaType(ct); err != nil || !strings.Contains(ct, "/") {
		return false, fmt.Errorf("request body content type %q is not a media type (type/subtype)", ct)
	}
	b.op.BodyKind = "binary"
	b.op.BodyContentType = ct
	return true, nil
}

func oaWord(cli bool, forCLI, forSDK string) string {
	if cli {
		return forCLI
	}
	return forSDK
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
