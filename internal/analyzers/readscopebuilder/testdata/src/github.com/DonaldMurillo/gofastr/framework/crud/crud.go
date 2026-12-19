package crud

import "github.com/DonaldMurillo/gofastr/framework/entity"

type CrudHandler struct{}

func entityReadScope(ent *entity.Entity) *entity.ReadScopeConfig {
	return ent.Config.Exposure.ReadScope
}

func readScopeFilters(ent *entity.Entity) int {
	rs := entityReadScope(ent)
	return len(rs.Filter)
}

func readScopeUnrestricted(ent *entity.Entity) bool {
	rs := entityReadScope(ent)
	return rs.Unrestricted != ""
}

func (ch *CrudHandler) readScopeAllowsRecord(ent *entity.Entity) bool {
	rs := entityReadScope(ent)
	return len(rs.Filter) == 0
}

func badDirectExposure(ent *entity.Entity) *entity.ReadScopeConfig {
	return ent.Config.Exposure.ReadScope // want "ReadScope must be read through entityReadScope/readScopeFilters"
}

func badDirectFilter(rs *entity.ReadScopeConfig) int {
	return len(rs.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
}

func badDirectUnrestricted(rs *entity.ReadScopeConfig) bool {
	return rs.Unrestricted != "" // want "ReadScope.Unrestricted must be checked only by readScopeUnrestricted"
}

func badHelperCall(ent *entity.Entity) *entity.ReadScopeConfig {
	return entityReadScope(ent) // want "entityReadScope may only be used by readScopeFilters"
}

func badFuncValue(ent *entity.Entity) *entity.ReadScopeConfig {
	f := entityReadScope // want "entityReadScope may only be used by readScopeFilters"
	return f(ent)
}

var badPkgLiteral = func(ent *entity.Entity) *entity.ReadScopeConfig {
	return ent.Config.Exposure.ReadScope // want "ReadScope must be read through entityReadScope/readScopeFilters"
}

type fakeHandler struct{}

func (fakeHandler) entityReadScope(ent *entity.Entity) *entity.ReadScopeConfig {
	return ent.Config.Exposure.ReadScope // want "ReadScope must be read through entityReadScope/readScopeFilters"
}

func (fakeHandler) readScopeFilters(rs *entity.ReadScopeConfig) int {
	return len(rs.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
}

func (fakeHandler) readScopeAllowsRecord(rs *entity.ReadScopeConfig) int {
	return len(rs.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
}

type exposureAlias = entity.ExposureConfig
type scopeAlias = entity.ReadScopeConfig

func badAliasExposure(e *exposureAlias) *entity.ReadScopeConfig {
	return e.ReadScope // want "ReadScope must be read through entityReadScope/readScopeFilters"
}

func badAliasFilter(r *scopeAlias) int {
	return len(r.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
}

type embeddedExposure struct {
	*entity.ExposureConfig
}

type embeddedScope struct {
	entity.ReadScopeConfig
}

func badEmbeddedExposure(w embeddedExposure) *entity.ReadScopeConfig {
	return w.ReadScope // want "ReadScope must be read through entityReadScope/readScopeFilters"
}

func badEmbeddedFilter(w embeddedScope) int {
	return len(w.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
}
