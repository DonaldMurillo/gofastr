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

// snapshot builds the cache lazily for struct-literal handlers, and rebuilds it when JSONCase was assigned after construction.
func (ch *CrudHandler) snapshot() *fieldCacheData {
	if fc := ch.fcache; fc != nil {
		if s := fc.load(); s != nil && s.jsonCase == ch.JSONCase {
			return s
		}
	}
	fieldCacheInitMu.Lock()
	defer fieldCacheInitMu.Unlock()
	if ch.fcache == nil {
		ch.fcache = newFieldCache(ch)
	}
	if s := ch.fcache.load(); s == nil || s.jsonCase != ch.JSONCase {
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
	s := &fieldCacheData{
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
	return s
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
	}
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
