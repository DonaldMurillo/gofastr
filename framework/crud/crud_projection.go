package crud

import (
	"net/url"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// projectFromRequestQ returns the visible columns ?fields= selects, by
// column or wire name, plus the key and required columns.
func (ch *CrudHandler) projectFromRequestQ(q url.Values) ([]string, error) {
	raw := strings.TrimSpace(q.Get("fields"))
	if raw == "" {
		return ch.visibleFields(), nil
	}
	visibleSet, jsonToDB := ch.visibleProjectionMaps()
	out, seen := ch.mandatoryProjectionCols(visibleSet)
	for p := range strings.SplitSeq(raw, ",") {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		col := name
		if db, ok := jsonToDB[name]; ok {
			col = db
		}
		if _, ok := visibleSet[col]; !ok {
			return nil, i18n.NewError(reasonUnknownProjection)
		}
		if _, dup := seen[col]; !dup {
			out = append(out, col)
			seen[col] = struct{}{}
		}
	}
	return out, nil
}

func (ch *CrudHandler) visibleProjectionMaps() (map[string]struct{}, map[string]string) {
	visible := ch.visibleFields()
	visibleSet := make(map[string]struct{}, len(visible))
	jsonToDB := make(map[string]string, len(visible))
	for _, c := range visible {
		visibleSet[c] = struct{}{}
		jsonToDB[ch.convertKey(c)] = c
	}
	return visibleSet, jsonToDB
}

func (ch *CrudHandler) mandatoryProjectionCols(visibleSet map[string]struct{}) ([]string, map[string]struct{}) {
	out := append([]string{}, ch.keyCols()...)
	seen := make(map[string]struct{}, len(out))
	for _, k := range out {
		seen[k] = struct{}{}
	}
	for _, f := range ch.snapshotFields() {
		if !f.Required || f.Hidden {
			continue
		}
		if _, vis := visibleSet[f.Name]; vis {
			if _, dup := seen[f.Name]; !dup {
				out = append(out, f.Name)
				seen[f.Name] = struct{}{}
			}
		}
	}
	return out, seen
}
