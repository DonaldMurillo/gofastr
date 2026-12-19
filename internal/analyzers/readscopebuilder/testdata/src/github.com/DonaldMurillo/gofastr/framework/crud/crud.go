package crud

import "github.com/DonaldMurillo/gofastr/framework/entity"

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

func readScopeAllowsRecord(ent *entity.Entity) bool {
	rs := entityReadScope(ent)
	return len(rs.Filter) == 0
}

func badDirectExposure(ent *entity.Entity) *entity.ReadScopeConfig {
	return ent.Config.Exposure.ReadScope // want "ReadScope must be read through entityReadScope/readScopeFilters"
}

func badDirectFilter(rs *entity.ReadScopeConfig) int {
	return len(rs.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
}

func badHelperCall(ent *entity.Entity) *entity.ReadScopeConfig {
	return entityReadScope(ent) // want "entityReadScope may only be called by readScopeFilters"
}
