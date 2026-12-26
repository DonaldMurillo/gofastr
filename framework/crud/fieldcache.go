package crud

import (
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

// fieldCacheData is one derived-field snapshot, never written after publish.
type fieldCacheData struct {
	fields           []schema.Field
	visible          []string
	visibleSet       map[string]struct{}
	rawColumnSet     map[string]struct{} // visible columns without a custom WireName
	visibleJSONs     []string
	wireKeyOf        map[string]string
	columnOfWire     map[string]string
	columnOfCamel    map[string]string
	columnOfSnake    map[string]string
	jsonColumns      map[string]struct{}
	jsonWireKeys     map[string]struct{}
	decimalWireKeys  map[string]struct{}
	dateWireKeys     map[string]struct{}
	dateColumns      map[string]struct{}
	timestampColumns map[string]struct{}
	boolColumns      map[string]struct{}
	keyCols          []string
	autoKeys         bool
	jsonCase         JSONCase
}

// fieldCache is held by pointer so inTx's handler copies share it.
type fieldCache struct {
	mu  sync.RWMutex
	cur *fieldCacheData
}

func (fc *fieldCache) load() *fieldCacheData {
	fc.mu.RLock()
	s := fc.cur
	fc.mu.RUnlock()
	return s
}

func (fc *fieldCache) publish(s *fieldCacheData) {
	fc.mu.Lock()
	fc.cur = s
	fc.mu.Unlock()
}

func newFieldCache(ch *CrudHandler) *fieldCache {
	fc := &fieldCache{}
	fc.publish(buildFieldSnapshot(ch))
	return fc
}

var fieldCacheInitMu sync.Mutex

// snapshot builds the cache lazily for struct-literal handlers, and rebuilds it when JSONCase or PrimaryKey changed after construction.
func (ch *CrudHandler) snapshot() *fieldCacheData {
	keyCols := ch.keyCols()
	if fc := ch.fcache; fc != nil {
		if s := fc.load(); s != nil && s.jsonCase == ch.JSONCase && slices.Equal(s.keyCols, keyCols) {
			return s
		}
	}
	fieldCacheInitMu.Lock()
	defer fieldCacheInitMu.Unlock()
	if ch.fcache == nil {
		ch.fcache = newFieldCache(ch)
	}
	if s := ch.fcache.load(); s == nil || s.jsonCase != ch.JSONCase || !slices.Equal(s.keyCols, keyCols) {
		ch.fcache.publish(buildFieldSnapshot(ch))
	}
	return ch.fcache.load()
}

// republishFieldSnapshot is for single-threaded host reads (VisibleFields), never the request path.
func (ch *CrudHandler) republishFieldSnapshot() {
	if ch.fcache == nil {
		return
	}
	ch.fcache.publish(buildFieldSnapshot(ch))
}

func buildFieldSnapshot(ch *CrudHandler) *fieldCacheData {
	s := newEmptyFieldSnapshot(ch.JSONCase)
	if ch.Entity == nil {
		return s
	}
	fields := ch.Entity.GetFields()
	s.fields = append([]schema.Field(nil), fields...)
	for _, f := range fields {
		s.indexField(ch, f)
	}
	s.visibleJSONs = convertedKeys(s.visible, func(col string) string { return s.wireKeyOf[col] })
	keyCols := ch.keyCols()
	s.keyCols = slices.Clone(keyCols)
	s.autoKeys = allKeysGoGenerated(keyCols, fields)
	return s
}

func newEmptyFieldSnapshot(jc JSONCase) *fieldCacheData {
	return &fieldCacheData{
		visibleSet:       map[string]struct{}{},
		rawColumnSet:     map[string]struct{}{},
		wireKeyOf:        map[string]string{},
		columnOfWire:     map[string]string{},
		columnOfCamel:    map[string]string{},
		columnOfSnake:    map[string]string{},
		jsonColumns:      map[string]struct{}{},
		jsonWireKeys:     map[string]struct{}{},
		decimalWireKeys:  map[string]struct{}{},
		dateWireKeys:     map[string]struct{}{},
		dateColumns:      map[string]struct{}{},
		timestampColumns: map[string]struct{}{},
		boolColumns:      map[string]struct{}{},
		jsonCase:         jc,
	}
}

func (s *fieldCacheData) indexField(ch *CrudHandler, f schema.Field) {
	wk := ch.wireKeyOfField(f)
	s.wireKeyOf[f.Name] = wk
	if _, exists := s.columnOfWire[wk]; !exists {
		s.columnOfWire[wk] = f.Name
	}
	for _, key := range []string{casing.ToCamel(f.Name), casing.ToCamel(wk)} {
		markKey(s.columnOfCamel, key, f.Name)
	}
	for _, key := range []string{casing.ToSnake(f.Name), casing.ToSnake(wk)} {
		markKey(s.columnOfSnake, key, f.Name)
	}
	s.indexFieldType(f, wk)
	if !f.Hidden {
		s.visible = append(s.visible, f.Name)
		s.visibleSet[f.Name] = struct{}{}
		if f.WireName == "" {
			s.rawColumnSet[f.Name] = struct{}{}
		}
	}
}

func (s *fieldCacheData) indexFieldType(f schema.Field, wk string) {
	switch f.Type {
	case schema.JSON:
		s.jsonColumns[f.Name] = struct{}{}
		s.jsonWireKeys[wk] = struct{}{}
	case schema.Decimal:
		s.decimalWireKeys[wk] = struct{}{}
	case schema.Date:
		s.dateWireKeys[wk] = struct{}{}
		s.dateColumns[f.Name] = struct{}{}
	case schema.Timestamp:
		s.timestampColumns[f.Name] = struct{}{}
	case schema.Bool:
		s.boolColumns[f.Name] = struct{}{}
	default:
		// Scalar and relation types need no extra column/wire index.
	}
}

// allKeysGoGenerated reports whether every key column is populated in Go
// before INSERT. AutoIncrement is omitted from INSERT and assigned by the DB;
// on SQLite composite or non-rowid PKs it can come back NULL and relies on
// refuseNullKey rolling back inside inTx.
func allKeysGoGenerated(keyCols []string, fields []schema.Field) bool {
	if len(keyCols) == 0 {
		return false
	}
	for _, kc := range keyCols {
		if !isGoGeneratedField(kc, fields) {
			return false
		}
	}
	return true
}

func isGoGeneratedField(name string, fields []schema.Field) bool {
	for _, f := range fields {
		if f.Name == name {
			return f.AutoGenerate != schema.AutoNone && f.AutoGenerate != schema.AutoIncrement
		}
	}
	return false
}

func (ch *CrudHandler) snapshotFields() []schema.Field {
	return ch.snapshot().fields
}

// queryFields types a Relation to an integer key as schema.Int, per call because Registry is set after NewCrudHandler.
func (ch *CrudHandler) queryFields() []schema.Field {
	fields := ch.snapshot().fields
	if ch.Registry == nil || ch.Entity == nil {
		return fields
	}
	out, cloned := fields, false
	for i, f := range fields {
		if f.Type != schema.Relation || f.RawType != "" || !entity.RelationHoldsInt(ch.Registry, ch.Entity, f.Name) {
			continue
		}
		if !cloned {
			out, cloned = slices.Clone(fields), true
		}
		out[i].Type = schema.Int
	}
	return out
}

func (ch *CrudHandler) queryField(name string) schema.Field {
	for _, f := range ch.queryFields() {
		if f.Name == name {
			return f
		}
	}
	return schema.Field{Name: name}
}

// markKey maps key to field, blanking it when another field already
// claimed the key: a blank means the key is ambiguous, not absent.
func markKey(m map[string]string, key, field string) {
	if prev, exists := m[key]; exists && prev != field {
		m[key] = ""
		return
	}
	m[key] = field
}
