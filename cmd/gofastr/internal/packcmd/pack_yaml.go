package packcmd

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
)

func writeYAMLMap(sb *strings.Builder, m map[string]any, indent int, order []string, path string) error {
	for _, k := range freeze.OrderedKeys(m, order) {
		if err := writeYAMLEntry(sb, k, m[k], indent, path); err != nil {
			return err
		}
	}
	return nil
}

func writeYAMLEntry(sb *strings.Builder, key string, val any, indent int, path string) error {
	if reason := coreyaml.KeyRejectReason(key); reason != "" {
		where := "the top-level map"
		if path != "" {
			where = strconv.Quote(path)
		}
		return fmt.Errorf("cannot emit %q as a map key under %s: %s", key, where, reason)
	}
	child := joinYAMLPath(path, key)
	pad := strings.Repeat(" ", indent)
	prefix := pad + coreyaml.FormatKey(key) + ":"
	switch v := val.(type) {
	case map[string]any:
		sb.WriteString(prefix + "\n")
		if len(v) == 0 {
			return nil
		}
		return writeYAMLMap(sb, v, indent+2, orderFor(key), child)
	case []any:
		return writeYAMLSlice(sb, prefix, v, indent+2, orderFor(key), child)
	default:
		sb.WriteString(prefix + " ")
		writeScalarInline(sb, val)
		sb.WriteString("\n")
		return nil
	}
}

func writeYAMLSlice(sb *strings.Builder, prefix string, list []any, itemIndent int, order []string, path string) error {
	if len(list) == 0 {
		sb.WriteString(prefix + " []\n")
		return nil
	}
	if allScalars(list) {
		sb.WriteString(prefix + " ")
		writeFlowList(sb, list)
		sb.WriteString("\n")
		return nil
	}
	sb.WriteString(prefix + "\n")
	for _, item := range list {
		if err := writeYAMLListItem(sb, item, itemIndent, order, path); err != nil {
			return err
		}
	}
	return nil
}

func writeYAMLListItem(sb *strings.Builder, item any, indent int, order []string, path string) error {
	pad := strings.Repeat(" ", indent)
	switch v := item.(type) {
	case map[string]any:
		if len(v) == 0 {
			sb.WriteString(pad + "-\n")
			return nil
		}
		var tmp strings.Builder
		if err := writeYAMLMap(&tmp, v, indent+2, order, path); err != nil {
			return err
		}
		sb.WriteString(pad + "- " + tmp.String()[indent+2:])
		return nil
	case []any:
		return writeYAMLSlice(sb, pad+"-", v, indent+2, order, path)
	case string:
		sb.WriteString(pad + "- ")
		if strings.Contains(v, ":") {
			sb.WriteString(quoteYAMLStringEscaped(v))
		} else {
			sb.WriteString(quoteYAMLString(v))
		}
		sb.WriteString("\n")
		return nil
	default:
		sb.WriteString(pad + "- ")
		writeScalarInline(sb, item)
		sb.WriteString("\n")
		return nil
	}
}

func joinYAMLPath(parent, key string) string {
	if parent == "" {
		return key
	}
	return parent + "." + key
}

func writeFlowList(sb *strings.Builder, list []any) {
	sb.WriteByte('[')
	for i, v := range list {
		if i > 0 {
			sb.WriteString(", ")
		}
		writeScalarInline(sb, v)
	}
	sb.WriteByte(']')
}

func writeScalarInline(sb *strings.Builder, v any) {
	switch t := v.(type) {
	case nil:
		sb.WriteString("null")
	case bool:
		if t {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	case int:
		sb.WriteString(strconv.Itoa(t))
	case int64:
		sb.WriteString(strconv.FormatInt(t, 10))
	case float64:
		sb.WriteString(formatYAMLFloat(t))
	case string:
		sb.WriteString(quoteYAMLString(t))
	default:
		sb.WriteString(quoteYAMLString(fmt.Sprint(t)))
	}
}

func formatYAMLFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

func allScalars(list []any) bool {
	for _, v := range list {
		switch v.(type) {
		case map[string]any, []any:
			return false
		}
	}
	return true
}

func quoteYAMLString(s string) string {
	if !coreyaml.NeedsQuote(s) {
		return s
	}
	return quoteYAMLStringEscaped(s)
}

func quoteYAMLStringEscaped(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case !unicode.IsPrint(r):
			switch {
			case r < 0x80:
				b.WriteString(fmt.Sprintf(`\x%02x`, r))
			case r < 0x10000:
				b.WriteString(fmt.Sprintf(`\u%04x`, r))
			default:
				b.WriteString(fmt.Sprintf(`\U%08x`, r))
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

var (
	topLevelOrder  = []string{"app", "entities", "screens", "nav", "seed", "endpoints", "hooks", "middleware", "plugins", "helpers"}
	appOrder       = []string{"name", "description", "base_url", "module", "db", "static_dir", "output_dir", "api_prefix", "public_openapi", "theme", "auth", "admin", "pwa", "llm_md", "entity_llm_md", "locale_prefixes"}
	entityOrder    = []string{"name", "table", "primary_key", "scope", "pagination", "exposure", "search_fields", "strict_input", "timestamps", "properties", "renames", "indices", "fields", "relations", "display", "states"}
	fieldOrder     = []string{"name", "type", "required", "unique", "default", "max", "min", "pattern", "values", "to", "many", "auto_generate", "read_only", "hidden", "no_query"}
	screenOrder    = []string{"name", "route", "title", "description", "type", "layout", "access", "body"}
	blockOrder     = []string{"kind", "type", "text", "level", "entity", "fields", "limit", "create", "bulk", "filter", "empty_text", "class", "href", "mode", "island", "widget", "props", "children", "actions"}
	relationOrder  = []string{"type", "name", "entity", "foreign_key", "through", "local_key", "foreign_key_target", "on_delete", "cascade_write", "hidden"}
	indexOrder     = []string{"name", "columns", "unique"}
	navOrder       = []string{"label", "href", "icon", "role", "items"}
	accessOrder    = []string{"auth", "role", "read", "create", "update", "delete"}
	readScopeOrder = []string{"unrestricted", "filter"}
	predicateOrder = []string{"field", "op", "value", "values"}
	dbOrder        = []string{"driver", "url"}
	authOrder      = []string{"enabled", "dev_mode", "base_path", "jwt_secret"}
	adminOrder     = []string{"path", "role", "enabled", "login_path", "seed_email", "seed_password"}
	endpointOrder  = []string{"name", "entity", "method", "path", "handler", "description", "mcp", "public", "hints"}
	hintOrder      = []string{"title", "read_only", "destructive", "idempotent", "open_world"}
	actionOrder    = []string{"name", "event", "client_js"}
	stubOrder      = []string{"name", "description"}
	seedOrder      = []string{"entity", "count", "weights", "rows"}
)

var orderByKey = map[string][]string{
	"app": appOrder, "entities": entityOrder, "screens": screenOrder,
	"body": blockOrder, "children": blockOrder, "fields": fieldOrder,
	"relations": relationOrder, "indices": indexOrder, "nav": navOrder,
	"items": navOrder, "access": accessOrder, "read_scope": readScopeOrder,
	"filter": predicateOrder, "db": dbOrder, "auth": authOrder,
	"admin": adminOrder, "endpoints": endpointOrder, "hints": hintOrder,
	"actions": actionOrder, "seed": seedOrder,
	"middleware": stubOrder, "plugins": stubOrder, "helpers": stubOrder,
}

func orderFor(key string) []string { return orderByKey[key] }
