package appspec

import (
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/schema"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
)

func decodeAppSpecSeed(node *coreyaml.Node) ([]AppSpecSeedEntity, error) {
	list, err := expectList(node, "seed")
	if err != nil {
		return nil, err
	}
	out := make([]AppSpecSeedEntity, 0, len(list))
	for i, item := range list {
		m, err := expectMap(item, fmt.Sprintf("seed[%d]", i))
		if err != nil {
			return nil, err
		}
		if err := rejectUnknownKeys(m, map[string]bool{"entity": true, "rows": true, "count": true, "weights": true}, fmt.Sprintf("seed[%d]", i)); err != nil {
			return nil, err
		}
		entity := stringValue(m["entity"])
		if entity == "" {
			return nil, fmt.Errorf("seed[%d]: entity is required", i)
		}
		var rows []map[string]any
		if rowsNode := m["rows"]; rowsNode != nil {
			rowList, err := expectList(rowsNode, fmt.Sprintf("seed[%d].rows", i))
			if err != nil {
				return nil, err
			}
			for j, rowNode := range rowList {
				rowMap, err := expectMap(rowNode, fmt.Sprintf("seed[%d].rows[%d]", i, j))
				if err != nil {
					return nil, err
				}
				row := make(map[string]any, len(rowMap))
				for k, v := range rowMap {
					row[k] = codegen.AnyValue(v)
				}
				rows = append(rows, row)
			}
		}
		count := 0
		if cn := m["count"]; cn != nil {
			var err error
			count, err = strictIntValue(cn, fmt.Sprintf("seed[%d].count", i))
			if err != nil {
				return nil, err
			}
			if count < 0 {
				return nil, fmt.Errorf("seed[%d].count must be >= 0", i)
			}
		}
		weights, err := decodeSeedWeights(m["weights"], fmt.Sprintf("seed[%d].weights", i))
		if err != nil {
			return nil, err
		}
		out = append(out, AppSpecSeedEntity{Entity: entity, Rows: rows, Count: count, Weights: weights})
	}
	return out, nil
}

func decodeSeedWeights(node *coreyaml.Node, label string) (map[string]map[string]int, error) {
	if node == nil {
		return nil, nil
	}
	cols, err := expectMap(node, label)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]int, len(cols))
	for col, child := range cols {
		valMap, err := expectMap(child, label+"."+col)
		if err != nil {
			return nil, err
		}
		vw := make(map[string]int, len(valMap))
		for val, wNode := range valMap {
			w, err := strictIntValue(wNode, fmt.Sprintf("%s.%s.%s", label, col, val))
			if err != nil {
				return nil, err
			}
			if w < 0 {
				return nil, fmt.Errorf("%s.%s.%s must be >= 0", label, col, val)
			}
			vw[val] = w
		}
		out[col] = vw
	}
	return out, nil
}

// AppSpecGenerateSeedRows builds n deterministic demo rows for an entity.
func AppSpecGenerateSeedRows(decl framework.EntityDeclaration, n int, weights map[string]map[string]int) []map[string]any {
	enumKey := appSpecSeedEnumKey(decl)
	columns := newSeedColumns(decl, n, weights, enumKey)
	rows := make([]map[string]any, 0, n)
	for r := 0; r < n; r++ {
		row := map[string]any{}
		for i, rest := len(enumKey)-1, r+1; i >= 0; i-- {
			vals := enumKey[i].Values
			row[enumKey[i].Name] = vals[rest%len(vals)]
			rest /= len(vals)
		}
		for _, c := range columns {
			if v := c.value(r); v != nil {
				row[c.field.Name] = v
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func appSpecSeedEnumKey(decl framework.EntityDeclaration) []framework.FieldDeclaration {
	if DeclKeyIsID(decl) {
		return nil
	}
	cols := make([]framework.FieldDeclaration, 0, len(decl.PrimaryKey))
	for _, name := range decl.PrimaryKey {
		i := slices.IndexFunc(decl.Fields, func(f framework.FieldDeclaration) bool { return f.Name == name })
		if i < 0 || !strings.EqualFold(strings.TrimSpace(decl.Fields[i].Type), "enum") || len(decl.Fields[i].Values) == 0 {
			return nil
		}
		f := decl.Fields[i]
		f.Values = nil
		for _, v := range decl.Fields[i].Values {
			if !slices.Contains(f.Values, v) {
				f.Values = append(f.Values, v)
			}
		}
		cols = append(cols, f)
	}
	return cols
}

func appSpecSeedIntKeyStart(f framework.FieldDeclaration) int {
	if f.Min == nil && f.Max == nil {
		return 1001
	}
	if f.Min != nil && *f.Min > 2 {
		return int(math.Ceil(math.Min(*f.Min, 1<<62)))
	}
	return 2
}

func appSpecCheckSeedKeys(decl framework.EntityDeclaration, seed AppSpecSeedEntity) error {
	cols := seedKeyColumns(decl)
	if cols == nil {
		return nil
	}
	held := map[string]bool{}
	for _, row := range seed.Rows {
		if k, missing := seedRowKey(cols, row); missing == "" {
			held[k] = true
		}
	}
	for r, row := range AppSpecGenerateSeedRows(decl, seed.Count, seed.Weights) {
		k, missing := seedRowKey(cols, row)
		if missing != "" {
			return fmt.Errorf("app spec: seed count for entity %q cannot fill the key column %q: every generated row would lack it and abort startup. Seed explicit rows instead, or let the server fill it with auto_generate", seed.Entity, missing)
		}
		if held[k] {
			return fmt.Errorf("app spec: seed count for entity %q generates the key (%s) a seeded row already holds: the repeated insert aborts startup. Change that explicit row's key or lower the count", seed.Entity, k)
		}
		held[k] = true
		for _, f := range cols {
			if msg := seedConstraintRejection(f, row[f.Name]); msg != "" {
				return fmt.Errorf("app spec: seed count %d for entity %q gives key %q the value %v on row %d, which startup refuses (%s), aborting it. Lower the count or widen the bounds", seed.Count, seed.Entity, f.Name, row[f.Name], r+1, msg)
			}
		}
	}
	return nil
}

// seedKeyColumns returns the declared key columns, or nil when the server fills one of them.
func seedKeyColumns(decl framework.EntityDeclaration) []framework.FieldDeclaration {
	var cols []framework.FieldDeclaration
	for _, c := range AppSpecKeyColNames(decl) {
		i := slices.IndexFunc(decl.Fields, func(f framework.FieldDeclaration) bool { return f.Name == c })
		if i < 0 || FieldAutoGenerated(decl.Fields[i]) {
			return nil
		}
		cols = append(cols, decl.Fields[i])
	}
	return cols
}

func seedRowKey(cols []framework.FieldDeclaration, row map[string]any) (key, missing string) {
	parts := make([]string, len(cols))
	for i, f := range cols {
		v := row[f.Name]
		if v == nil {
			return "", f.Name
		}
		parts[i] = strconv.Quote(seedKeyText(f, v))
	}
	return strings.Join(parts, ", "), ""
}

func seedKeyText(f framework.FieldDeclaration, v any) string {
	field, err := f.Field()
	if err != nil {
		return fmt.Sprint(v)
	}
	switch field.Type {
	case schema.Int:
		return seedIntText(v)
	case schema.Float, schema.Decimal:
		return seedNumberText(field.Type, AppSpecDecimalLiteral(v))
	case schema.Bool:
		return strconv.FormatBool(strings.EqualFold(fmt.Sprint(v), "true") || fmt.Sprint(v) == "1")
	case schema.Date, schema.Timestamp:
		for _, spelling := range seedBootSpellings(field, v) {
			if schema.Validate(field, spelling) == nil {
				return fmt.Sprint(schema.TimestampArg(spelling))
			}
		}
		return fmt.Sprint(v)
	default:
		return fmt.Sprint(v)
	}
}

func seedNumberText(t schema.FieldType, text string) string {
	if !schema.DecimalRegexp.MatchString(text) || !schema.DecimalExponentFits(text) {
		return text
	}
	if t == schema.Decimal {
		n, _ := new(big.Rat).SetString(text)
		return n.RatString()
	}
	n, _ := strconv.ParseFloat(text, 64)
	return strconv.FormatFloat(n, 'g', -1, 64)
}

func seedIntText(v any) string {
	switch n := v.(type) {
	case float64:
		if n == math.Trunc(n) && math.Abs(n) < 1<<63 {
			return strconv.FormatInt(int64(n), 10)
		}
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64); err == nil {
			return strconv.FormatInt(i, 10)
		}
	}
	return fmt.Sprint(v)
}

func appSpecTextType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "", "string", "text":
		return true
	}
	return false
}

func appSpecIntType(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "int", "integer", "bigint":
		return true
	}
	return false
}

func appSpecSeedStringValue(f framework.FieldDeclaration, singular string, r int) string {
	name := strings.ToLower(f.Name)
	switch {
	case strings.Contains(name, "email"):
		return fmt.Sprintf("%s%d@example.com", strings.ToLower(strings.ReplaceAll(singular, " ", "")), r+1)
	case strings.Contains(name, "slug"):
		return fmt.Sprintf("%s-%d", strings.ToLower(strings.ReplaceAll(singular, " ", "-")), r+1)
	case strings.Contains(name, "url"), strings.Contains(name, "link"):
		return fmt.Sprintf("https://example.com/%d", r+1)
	case name == "name" || name == "title" || strings.HasSuffix(name, "_name") || strings.HasSuffix(name, "_title"):
		return fmt.Sprintf("%s %d", singular, r+1)
	case strings.EqualFold(f.Type, "text") || strings.Contains(name, "description") || strings.Contains(name, "body") || strings.Contains(name, "notes"):
		return fmt.Sprintf("Sample %s for %s %d.", strings.ReplaceAll(name, "_", " "), strings.ToLower(singular), r+1)
	default:
		return fmt.Sprintf("%s %d", humanizeFieldLabel(f.Name), r+1)
	}
}

func appSpecSeedHash(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

func appSpecEnumDistribution(seedKey, col string, values []string, weights map[string]int, n int) []string {
	if len(values) == 0 || n <= 0 {
		return nil
	}
	w := make([]int, len(values))
	total := 0
	explicit := len(weights) > 0
	for i, v := range values {
		if explicit {
			w[i] = weights[v]
		} else {
			w[i] = 1 + int(appSpecSeedHash(seedKey+"|"+col+"|"+v)%7)
		}
		total += w[i]
	}
	if total == 0 {
		for i := range w {
			w[i] = 1
		}
		total = len(w)
	}
	if !explicit && len(w) > 1 {
		allEqual := true
		for i := 1; i < len(w); i++ {
			if w[i] != w[0] {
				allEqual = false
				break
			}
		}
		if allEqual {
			w[0]++
			total++
		}
	}
	counts := make([]int, len(values))
	type rem struct {
		idx  int
		frac float64
	}
	rems := make([]rem, len(values))
	assigned := 0
	for i := range values {
		q := float64(n) * float64(w[i]) / float64(total)
		counts[i] = int(math.Floor(q))
		rems[i] = rem{i, q - math.Floor(q)}
		assigned += counts[i]
	}
	sort.SliceStable(rems, func(a, b int) bool { return rems[a].frac > rems[b].frac })
	for k := 0; assigned < n && len(rems) > 0; k++ {
		counts[rems[k%len(rems)].idx]++
		assigned++
	}
	out := make([]string, 0, n)
	remaining := make([]int, len(counts))
	copy(remaining, counts)
	for len(out) < n {
		progressed := false
		for i := range values {
			if remaining[i] > 0 {
				out = append(out, values[i])
				remaining[i]--
				progressed = true
				if len(out) == n {
					break
				}
			}
		}
		if !progressed {
			break
		}
	}
	return out
}

func validateAppSpecSeedTypes(bp AppSpec, entitiesByName map[string]framework.EntityDeclaration) error {
	var errs schemaErrors
	refs := newSeedRefs(bp, entitiesByName)
	for _, seed := range bp.Seed {
		decl, known := entitiesByName[seed.Entity]
		if !known {
			errs.add(fmt.Errorf("app spec: seed targets unknown entity %q: declare an entity named %q under entities: (or fix the seed's entity: value)", seed.Entity, seed.Entity))
			continue
		}
		for i, row := range seed.Rows {
			validateSeedRowTypes(&errs, entitiesByName, decl, i+1, row)
		}
		validateSeedOwner(&errs, bp, decl)
		validateSeedBoots(&errs, bp, decl, seed)
		refs.check(&errs, seed)
	}
	return errs.err()
}

func validateSeedRowTypes(errs *schemaErrors, entitiesByName map[string]framework.EntityDeclaration, decl framework.EntityDeclaration, n int, row map[string]any) {
	for _, name := range slices.Sorted(maps.Keys(row)) {
		value := row[name]
		field, fieldKind := appSpecSeedFieldKind(decl, name)
		if !fieldKind {
			continue
		}
		reason := seedValueRejection(field, value)
		if reason == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(field.Type), "relation") && strings.TrimSpace(field.To) != "" {
			if target, ok := entitiesByName[strings.TrimSpace(field.To)]; ok {
				errs.add(fmt.Errorf("app spec: seed row %d for entity %q sets %q to %v: a relation column holds the target row's id, and every generated entity's id is a UUID string, so a number can never satisfy it; reference a row seeded earlier in the same pass instead: %q", n, decl.Name, name, value, "@"+strings.TrimSpace(field.To)+"."+appSpecDisplayField(target)+"=<value>"))
				continue
			}
		}
		errs.add(fmt.Errorf("app spec: seed row %d for entity %q sets %q (type %s) to %v: the generated app would reject it at boot: %s", n, decl.Name, name, field.Type, value, reason))
	}
}

// ValidateAppSpecSeedStructure checks which seed rows run and in what order: entities, blocks, columns, keys and references.
func ValidateAppSpecSeedStructure(bp AppSpec, entitiesByName map[string]framework.EntityDeclaration) error {
	var errs schemaErrors
	seeded := map[string]bool{}
	for _, seed := range bp.Seed {
		decl, known := entitiesByName[seed.Entity]
		if seeded[seed.Entity] {
			errs.add(fmt.Errorf("app spec: duplicate seed blocks for entity %q: the generated seed hook skips later blocks once the entity has rows, so only the first block's rows would land; merge them into one block", seed.Entity))
		}
		seeded[seed.Entity] = true
		if !known {
			continue
		}
		if seed.Count > 0 {
			keyCols := AppSpecKeyColNames(decl)
			fits := true
			for _, f := range decl.Fields {
				isKey := slices.Contains(keyCols, f.Name)
				if isKey && strings.EqualFold(strings.TrimSpace(f.Type), "relation") {
					fits = false
				}
				if strings.EqualFold(strings.TrimSpace(f.Type), "relation") && (f.Required || isKey) {
					errs.add(fmt.Errorf("app spec: seed count for entity %q cannot fabricate the required relation %q: every generated row would lack it and fail CreateOne's required check, aborting startup. Seed explicit rows instead (reference a row seeded earlier with %q)", seed.Entity, f.Name, "@"+strings.TrimSpace(f.To)+"."+appSpecSeedRefFieldHint(entitiesByName, f.To)+"=<value>"))
				}
			}
			if key := appSpecSeedEnumKey(decl); key != nil {
				combos, enough := 1, false
				for _, f := range key {
					if combos > seed.Count/len(f.Values) {
						enough = true
						break
					}
					combos *= len(f.Values)
				}
				if !enough && seed.Count > combos-1 {
					fits = false
					errs.add(fmt.Errorf("app spec: seed count %d for entity %q exceeds its key: (%s) has %d values, one of them kept for the generated e2e test, so a generated row would repeat a key and abort startup. Lower the count to %d or seed explicit rows", seed.Count, seed.Entity, strings.Join(decl.PrimaryKey, ", "), combos, combos-1))
				}
			}
			if fits {
				if err := appSpecCheckSeedKeys(decl, seed); err != nil {
					errs.add(err)
				}
			}
		}
		for i, row := range seed.Rows {
			for _, name := range slices.Sorted(maps.Keys(row)) {
				if _, ok := appSpecSeedFieldKind(decl, name); !ok {
					errs.add(fmt.Errorf("app spec: seed row %d for entity %q sets %q, which matches no declared column: the value would be silently dropped at boot. Fix the key, or declare the column on the entity", i+1, seed.Entity, name))
					continue
				}
				if ref, ok := appSpecSeedRefTarget(fmt.Sprint(row[name])); ok {
					if _, isAppSpecEntity := entitiesByName[ref]; isAppSpecEntity && !seeded[ref] {
						errs.add(fmt.Errorf("app spec: seed row %d for entity %q references %q, but %s is seeded later (or never): resolveSeedRefs runs at boot in block order and leaves unresolvable references as-is, so the shipped app aborts on a fresh database. Seed %s first, or in the same block", i+1, seed.Entity, fmt.Sprint(row[name]), ref, ref))
					}
				}
			}
		}
	}
	return errs.err()
}

func appSpecSeedRefTarget(v string) (entity string, ok bool) {
	if !strings.HasPrefix(v, "@") {
		return "", false
	}
	rest := v[1:]
	dot := strings.IndexByte(rest, '.')
	eq := strings.IndexByte(rest, '=')
	if dot < 1 || eq <= dot+1 {
		return "", false
	}
	return rest[:dot], true
}

func appSpecSeedRefFieldHint(entitiesByName map[string]framework.EntityDeclaration, target string) string {
	if decl, ok := entitiesByName[strings.TrimSpace(target)]; ok {
		return appSpecDisplayField(decl)
	}
	return "id"
}

func appSpecSeedFieldKind(decl framework.EntityDeclaration, name string) (framework.FieldDeclaration, bool) {
	for _, f := range decl.Fields {
		if f.Name == name {
			return f, true
		}
	}
	if name == "id" {
		return framework.FieldDeclaration{Name: "id", Type: "uuid"}, true
	}
	return framework.FieldDeclaration{}, false
}

func seedValueRejection(field framework.FieldDeclaration, value any) string {
	if value == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(field.Type)) {
	case "relation", "uuid":
		if _, ok := value.(string); !ok {
			return "must be a string reference"
		}
	case "string", "text", "enum", "timestamp", "date", "image", "file":
		s, ok := value.(string)
		if !ok {
			return "must be a string"
		}
		if strings.EqualFold(strings.TrimSpace(field.Type), "enum") && len(field.Values) > 0 {
			for _, allowed := range field.Values {
				if s == allowed {
					return ""
				}
			}
			return fmt.Sprintf("must be one of %v", field.Values)
		}
	case "int", "integer":
		switch v := value.(type) {
		case int64:
		case float64:
			if v != math.Trunc(v) {
				return "must be an integer"
			}
		case string:
			if _, err := strconv.ParseInt(v, 10, 64); err != nil {
				return "must be an integer"
			}
		default:
			return "must be an integer"
		}
	case "float", "number":
		switch value.(type) {
		case int64, float64:
		default:
			return "must be a number"
		}
	case "decimal":
		switch value.(type) {
		case string, int64, float64:
		default:
			return "must be a decimal string"
		}
	case "bool", "boolean":
		switch v := value.(type) {
		case bool:
		case int64:
			if v != 0 && v != 1 {
				return "must be true or false"
			}
		case float64:
			if v != 0 && v != 1 {
				return "must be true or false"
			}
		case string:
			switch strings.ToLower(v) {
			case "true", "false", "1", "0":
			default:
				return "must be true or false"
			}
		default:
			return "must be true or false"
		}
	case "json":
	}
	return seedConstraintRejection(field, value)
}

func seedConstraintRejection(field framework.FieldDeclaration, value any) string {
	bootField, err := field.Field()
	if err != nil {
		return ""
	}
	if bootField.Type == schema.Decimal {
		value = AppSpecDecimalLiteral(value)
	}
	if value == "" && bootField.Type != schema.String && bootField.Type != schema.Text {
		value = nil
	}
	if value != nil && !seedValueInFinalForm(bootField, value) {
		return ""
	}
	for _, spelling := range seedBootSpellings(bootField, value) {
		if err = schema.Validate(bootField, spelling); err == nil {
			return ""
		}
	}
	return err.Error()
}

// AppSpecDecimalLiteral is the text the generated seed stores for a decimal column's value.
func AppSpecDecimalLiteral(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// seedBootSpellings lists the forms a create reads a date or timestamp as; any one the field takes will do.
func seedBootSpellings(f schema.Field, value any) []any {
	s, isText := value.(string)
	if isText && f.Type == schema.Date {
		day, _, _ := strings.Cut(s, "T00:00:00")
		return []any{value, day}
	}
	if isText && f.Type == schema.Timestamp {
		return []any{s + "Z", s + ":00Z", value}
	}
	return []any{value}
}

func seedValueInFinalForm(f schema.Field, value any) bool {
	switch f.Type {
	case schema.String, schema.Text, schema.Enum, schema.UUID, schema.Relation, schema.Decimal, schema.Date, schema.Timestamp, schema.JSON:
		_, ok := value.(string)
		return ok
	case schema.Int:
		switch v := value.(type) {
		case int, int64, string:
			return true
		case float64:
			return v == math.Trunc(v)
		}
		return false
	case schema.Float:
		switch value.(type) {
		case int64, float64:
			return true
		}
		return false
	case schema.Bool:
		_, ok := value.(bool)
		return ok
	default:
		return false
	}
}
