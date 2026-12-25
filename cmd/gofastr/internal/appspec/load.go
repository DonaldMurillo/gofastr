package appspec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

func LoadAppSpec(path string) (AppSpec, error) {
	return LoadAppSpecPath(path, true)
}

func LoadAppSpecPath(path string, validate bool) (AppSpec, error) {
	info, err := os.Stat(path)
	if err != nil {
		return AppSpec{}, err
	}
	var bp AppSpec
	if info.IsDir() {
		bp, err = loadAppSpecDir(path)
	} else {
		bp, err = DecodeAppSpecFile(path)
	}
	if err != nil {
		return AppSpec{}, err
	}
	if validate {
		if err := ValidateAppSpec(bp); err != nil {
			return AppSpec{}, err
		}
	}
	return bp, nil
}

func loadAppSpecDir(path string) (AppSpec, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return AppSpec{}, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return AppSpec{}, err
	}
	defer root.Close()
	var merged AppSpec
	foundAppSpec := false
	appNode := &coreyaml.Node{Kind: coreyaml.Map, Map: map[string]*coreyaml.Node{}}
	appKeyFile := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() || !isAppSpecFile(entry.Name()) {
			continue
		}
		foundAppSpec = true
		next, err := loadAppSpecDirEntry(root, path, entry.Name(), appNode, appKeyFile)
		if err != nil {
			return AppSpec{}, err
		}
		merged = MergeAppSpecs(merged, next)
	}
	if !foundAppSpec {
		return AppSpec{}, fmt.Errorf("app spec directory %q does not contain any app spec files", path)
	}
	if len(appKeyFile) > 0 {
		app, err := decodeAppSpecApp(appNode)
		if err != nil {
			return AppSpec{}, fmt.Errorf("app spec directory %q: %w", path, err)
		}
		merged.App = app
	}
	merged.appless = len(appKeyFile) == 0
	return merged, nil
}

func loadAppSpecDirEntry(root *os.Root, dir, name string, appNode *coreyaml.Node, appKeyFile map[string]string) (AppSpec, error) {
	data, err := root.ReadFile(name)
	if err != nil {
		return AppSpec{}, fragmentError{name, err}
	}
	node, err := parseAppSpecBytes(filepath.Join(dir, name), data)
	if err != nil {
		return AppSpec{}, fragmentError{name, err}
	}
	next, err := DecodeAppSpec(node)
	if err != nil {
		return AppSpec{}, fragmentError{name, err}
	}
	if node.Kind == coreyaml.Map && node.Map["app"] != nil {
		if err := mergeAppNode(appNode, node.Map["app"], "app", name, appKeyFile); err != nil {
			return AppSpec{}, fmt.Errorf("app spec directory %q: %w", dir, err)
		}
	}
	return next, nil
}

// RootFileNames are the app spec file names probed at a project root, in order.
var RootFileNames = []string{"gofastr.yml", "gofastr.yaml", "gofastr.json"}

func DecodeAppSpecFile(path string) (AppSpec, error) {
	node, err := parseAppSpecFile(path)
	if err != nil {
		return AppSpec{}, err
	}
	return DecodeAppSpec(node)
}

type fragmentError struct {
	file string
	err  error
}

func (e fragmentError) Error() string {
	return "app spec: " + e.file + ": " + strings.TrimPrefix(e.err.Error(), "app spec: ")
}

func (e fragmentError) Unwrap() error { return e.err }

func parseAppSpecFile(path string) (*coreyaml.Node, error) {
	if !isAppSpecFile(path) {
		return nil, fmt.Errorf("app spec %q must be .yml, .yaml, or .json", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseAppSpecBytes(path, data)
}

func parseAppSpecBytes(path string, data []byte) (*coreyaml.Node, error) {
	if strings.EqualFold(filepath.Ext(path), ".json") {
		raw, err := strictJSONValue(data)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		return yamlNodeFromJSON(raw), nil
	}
	return coreyaml.Parse(string(data))
}

func mergeAppNode(dst, src *coreyaml.Node, keyPath, file string, seen map[string]string) error {
	if src.Kind != coreyaml.Map {
		return fmt.Errorf("%s: %s must be a map at line %d", file, keyPath, src.Line)
	}
	for _, key := range slices.Sorted(maps.Keys(src.Map)) {
		if err := mergeAppKey(dst, key, src.Map[key], keyPath+"."+key, file, seen); err != nil {
			return err
		}
	}
	return nil
}

func mergeAppKey(dst *coreyaml.Node, key string, child *coreyaml.Node, childPath, file string, seen map[string]string) error {
	existing, ok := dst.Map[key]
	if !ok {
		if child != nil && child.Kind == coreyaml.Map {
			existing = &coreyaml.Node{Kind: coreyaml.Map, Map: map[string]*coreyaml.Node{}, Line: child.Line, Column: child.Column}
			dst.Map[key], seen[childPath] = existing, file
			return mergeAppNode(existing, child, childPath, file, seen)
		}
		dst.Map[key], seen[childPath] = child, file
		return nil
	}
	if existing != nil && existing.Kind == coreyaml.Map && child != nil && child.Kind == coreyaml.Map {
		return mergeAppNode(existing, child, childPath, file, seen)
	}
	return fmt.Errorf("%s is set in both %s and %s; set it in one file", childPath, seen[childPath], file)
}

type jsonEmptyObject struct{}

func yamlNodeFromJSON(value any) *coreyaml.Node {
	switch v := value.(type) {
	case map[string]any:
		out := &coreyaml.Node{Kind: coreyaml.Map, Map: map[string]*coreyaml.Node{}, Line: 1, Column: 1}
		if len(v) == 0 {
			out.Value = jsonEmptyObject{}
		}
		for key, child := range v {
			out.Map[key] = yamlNodeFromJSON(child)
		}
		return out
	case []any:
		out := &coreyaml.Node{Kind: coreyaml.List, Line: 1, Column: 1}
		for _, child := range v {
			out.List = append(out.List, yamlNodeFromJSON(child))
		}
		return out
	default:
		return &coreyaml.Node{Kind: coreyaml.Scalar, Value: v, Line: 1, Column: 1}
	}
}

func strictJSONValue(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	v, err := decodeJSONValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("unexpected trailing data after JSON value")
		}
		return nil, err
	}
	return v, nil
}

func decodeJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		return decodeJSONObject(dec)
	case '[':
		return decodeJSONArray(dec)
	default:
		return nil, fmt.Errorf("unexpected delimiter %v", delim)
	}
}

func decodeJSONObject(dec *json.Decoder) (map[string]any, error) {
	obj := map[string]any{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("object key is not a string")
		}
		if _, dup := obj[key]; dup {
			return nil, fmt.Errorf("duplicate object key %q (silent last-wins would override the value a reviewer believes is in force)", key)
		}
		val, err := decodeJSONValue(dec)
		if err != nil {
			return nil, err
		}
		obj[key] = val
	}
	_, err := dec.Token()
	return obj, err
}

func decodeJSONArray(dec *json.Decoder) ([]any, error) {
	arr := []any{}
	for dec.More() {
		val, err := decodeJSONValue(dec)
		if err != nil {
			return nil, err
		}
		arr = append(arr, val)
	}
	_, err := dec.Token()
	return arr, err
}

func isAppSpecFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yml" || ext == ".yaml" || ext == ".json"
}

// MergeAppSpecs appends b's list sections to a's and keeps a.App, or b.App when a's is zero.
func MergeAppSpecs(a, b AppSpec) AppSpec {
	if reflect.ValueOf(a.App).IsZero() {
		a.App = b.App
	}
	a.Entities = append(a.Entities, b.Entities...)
	a.Screens = append(a.Screens, b.Screens...)
	a.Nav = append(a.Nav, b.Nav...)
	a.Seed = append(a.Seed, b.Seed...)
	a.Endpoints = append(a.Endpoints, b.Endpoints...)
	a.Hooks = append(a.Hooks, b.Hooks...)
	a.Middleware = append(a.Middleware, b.Middleware...)
	a.Plugins = append(a.Plugins, b.Plugins...)
	a.Helpers = append(a.Helpers, b.Helpers...)
	return a
}
