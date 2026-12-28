package crud

import (
	"slices"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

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

func (ch *CrudHandler) republishFieldSnapshot() {
	if ch.fcache == nil {
		return
	}
	ch.fcache.publish(buildFieldSnapshot(ch))
}

func buildFieldSnapshot(ch *CrudHandler) *fieldCacheData {
	s := &fieldCacheData{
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
		jsonCase:         ch.JSONCase,
	}
	if ch.Entity == nil {
		return s
	}
	s.fields = append([]schema.Field(nil), ch.Entity.GetFields()...)
	for _, f := range s.fields {
		s.addField(f, ch.wireKeyOfField(f))
	}
	s.visibleJSONs = convertedKeys(s.visible, func(col string) string { return s.wireKeyOf[col] })
	s.keyCols = slices.Clone(ch.keyCols())
	s.autoKeys = allKeysUUID(s.keyCols, s.fields)
	return s
}

// allKeysUUID reports whether every key column is a UUID made here before
// INSERT, which no other row can hold. AutoIncrement is assigned by the DB; on
// SQLite composite or non-rowid PKs it can come back NULL and relies on
// refuseNullKey rolling back inside inTx.
func allKeysUUID(keyCols []string, fields []schema.Field) bool {
	for _, kc := range keyCols {
		if !slices.ContainsFunc(fields, func(f schema.Field) bool {
			return f.Name == kc && f.AutoGenerate == schema.AutoUUID
		}) {
			return false
		}
	}
	return len(keyCols) > 0
}

func (s *fieldCacheData) addField(f schema.Field, wk string) {
	s.wireKeyOf[f.Name] = wk
	if _, exists := s.columnOfWire[wk]; !exists {
		s.columnOfWire[wk] = f.Name
	}
	markKey(s.columnOfCamel, casing.ToCamel(f.Name), f.Name)
	markKey(s.columnOfCamel, casing.ToCamel(wk), f.Name)
	markKey(s.columnOfSnake, casing.ToSnake(f.Name), f.Name)
	markKey(s.columnOfSnake, casing.ToSnake(wk), f.Name)
	switch f.Type {
	case schema.JSON:
		s.jsonColumns[f.Name], s.jsonWireKeys[wk] = struct{}{}, struct{}{}
	case schema.Decimal:
		s.decimalWireKeys[wk] = struct{}{}
	case schema.Date:
		s.dateWireKeys[wk], s.dateColumns[f.Name] = struct{}{}, struct{}{}
	case schema.Timestamp:
		s.timestampColumns[f.Name] = struct{}{}
	case schema.Bool:
		s.boolColumns[f.Name] = struct{}{}
	default:
	}
	if !f.Hidden {
		s.visible = append(s.visible, f.Name)
		s.visibleSet[f.Name] = struct{}{}
		if f.WireName == "" {
			s.rawColumnSet[f.Name] = struct{}{}
		}
	}
}

func (ch *CrudHandler) snapshotFields() []schema.Field {
	return ch.snapshot().fields
}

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

func markKey(m map[string]string, key, field string) {
	if prev, exists := m[key]; exists && prev != field {
		m[key] = ""
		return
	}
	m[key] = field
}
