package livehub

import (
	"fmt"
	"strings"
)

// Topic shapes. A topic is a string only these helpers build.
func entityTopic(entity string) string     { return entity }
func recordTopic(entity, id string) string { return entity + "#" + id }
func columnTopic(entity, col string, v any) string {
	return columnPrefix(entity, col) + valueString(v)
}
func columnPrefix(entity, col string) string { return entity + ":" + col + "=" }

// valueTopic is the topic a By or Actor column holding v listens to: the
// record's own topic when col is the entity's key, which every write of
// the record marks with or without values (live/key-regions-ride-the-record).
func (h *Hub) valueTopic(entity, col, v string) string {
	if col == h.recordKey(entity) {
		return recordTopic(entity, v)
	}
	return columnTopic(entity, col, v)
}

// topicEntity is the entity a topic belongs to.
func topicEntity(t string) string {
	if i := strings.IndexAny(t, "#:"); i >= 0 {
		return t[:i]
	}
	return t
}

// topicPrefix is the entity:col= part of a column topic, "" for others.
func topicPrefix(t string) string {
	i := strings.IndexByte(t, ':')
	if i < 0 {
		return ""
	}
	j := strings.IndexByte(t[i:], '=')
	if j < 0 {
		return ""
	}
	return t[:i+j+1]
}

// valueString formats a column value the same way whether it came from a
// scanned row, a request param or app code: integers and integral floats
// print without a decimal point.
func valueString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprint(int64(x))
		}
	case float32:
		if x == float32(int64(x)) {
			return fmt.Sprint(int64(x))
		}
	}
	return fmt.Sprint(v)
}

// change is one committed write as the topic index sees it.
type change struct {
	entity, id string
	values     map[string][]string // By column → every value it held, complete
	unknown    []string            // By columns whose old values are unknown
	key        string              // the entity's key column; its values name record topics
	wide       bool                // dirty every topic of the entity
	all        bool                // resync every stream: the transaction passed every bound
	origin     string              // the live id of the connection whose mutation wrote it
}

// topics lists the exact topics c dirties; prefixes lists the entity:col=
// prefixes whose every topic it dirties.
func (c change) topics() (topics, prefixes []string) {
	topics = append(topics, entityTopic(c.entity))
	if c.id != "" {
		topics = append(topics, recordTopic(c.entity, c.id))
	}
	for col, vals := range c.values {
		for _, v := range vals {
			if col == c.key {
				topics = append(topics, recordTopic(c.entity, v))
			} else {
				topics = append(topics, columnTopic(c.entity, col, v))
			}
		}
	}
	for _, col := range c.unknown {
		prefixes = append(prefixes, columnPrefix(c.entity, col))
	}
	return topics, prefixes
}
