package crud

import "github.com/DonaldMurillo/gofastr/framework/entity"

type CrudHandler struct{}

func entityReadScope(ent *entity.Entity) *entity.ReadScopeConfig {
	rs := ent.Config.Exposure.ReadScope
	_ = rs.Filter       // want "ReadScope.Filter must be built only by readScopeFilters"
	_ = rs.Unrestricted // want "ReadScope.Unrestricted must be checked only by readScopeUnrestricted"
	return rs
}

func readScopeFilters(ent *entity.Entity) int {
	rs := entityReadScope(ent)
	_ = rs.Unrestricted // want "ReadScope.Unrestricted must be checked only by readScopeUnrestricted"
	return len(rs.Filter)
}

func readScopeUnrestricted(ent *entity.Entity) bool {
	rs := entityReadScope(ent)
	_ = len(rs.Filter) // want "ReadScope.Filter must be built only by readScopeFilters"
	return rs.Unrestricted != ""
}

func (ch *CrudHandler) readScopeAllowsRecord(ent *entity.Entity) bool {
	rs := entityReadScope(ent)
	_ = rs.Unrestricted // want "ReadScope.Unrestricted must be checked only by readScopeUnrestricted"
	return len(rs.Filter) == 0
}

type localScope entity.ReadScopeConfig
type localExposure entity.ExposureConfig

func badTypeLaunder(rs *entity.ReadScopeConfig, ex *entity.ExposureConfig) int {
	ls := (*localScope)(rs)    // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
	le := (*localExposure)(ex) // want "converting ExposureConfig to another type bypasses readscopebuilder"
	_ = le.ReadScope
	return len(ls.Filter)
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

func badUnnamedStructAssign(ent *entity.Entity) []entity.RowPredicate {
	var ex struct { // want "converting ExposureConfig to another type bypasses readscopebuilder"
		ReadScope *entity.ReadScopeConfig
	} = *ent.Config.Exposure
	var rs struct { // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
		Filter       []entity.RowPredicate
		Unrestricted string
	} = *ex.ReadScope
	_ = rs.Unrestricted
	return rs.Filter
}

func launderGeneric[A ~struct {
	Filter       []entity.RowPredicate
	Unrestricted string
}](x A) localScope {
	return localScope(x)
}

func badGenericLaunder(rs *entity.ReadScopeConfig) int {
	return len(launderGeneric(*rs).Filter) // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
}

func badGenericFuncVal(rs *entity.ReadScopeConfig) int {
	fn := launderGeneric[entity.ReadScopeConfig] // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
	return len(fn(*rs).Filter)
}

func sinkUnnamed(x struct {
	Filter       []entity.RowPredicate
	Unrestricted string
}) int {
	return len(x.Filter)
}

func badUnnamedArg(rs *entity.ReadScopeConfig) int {
	return sinkUnnamed(*rs) // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
}

func badUnnamedReturn(rs *entity.ReadScopeConfig) struct {
	Filter       []entity.RowPredicate
	Unrestricted string
} {
	return *rs // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
}

func okGenericIdentity[T any](x T) T {
	return x
}

func okUseGenericIdentity(rs *entity.ReadScopeConfig) *entity.ReadScopeConfig {
	return okGenericIdentity(rs)
}

func okVariadicAny(...any) {}

func okCollectGeneric[T any](xs ...T) []T { return xs }

func okUseVariadics(rs *entity.ReadScopeConfig, xs []*entity.ReadScopeConfig) {
	okVariadicAny(rs, *rs)
	_ = okCollectGeneric(rs)
	_ = okCollectGeneric(xs...)
}

func sinkUnnamedVariadic(xs ...struct {
	Filter       []entity.RowPredicate
	Unrestricted string
}) int {
	return len(xs)
}

func badUnnamedVariadic(rs *entity.ReadScopeConfig) int {
	return sinkUnnamedVariadic(*rs, *rs) // want "converting ReadScopeConfig to another type bypasses readscopebuilder" "converting ReadScopeConfig to another type bypasses readscopebuilder"
}

func okSameComparable[T comparable](a, b T) bool { return a == b }

func okUseComparable(a, b *entity.ReadScopeConfig) bool { return okSameComparable(a, b) }

type namedSink func(struct {
	Filter       []entity.RowPredicate
	Unrestricted string
}) int

func badNamedFuncType(fn namedSink, rs *entity.ReadScopeConfig) int {
	return fn(*rs) // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
}

func pairScope(rs *entity.ReadScopeConfig) (entity.ReadScopeConfig, int) {
	return *rs, 1
}

func badMultiResultAssign(rs *entity.ReadScopeConfig) int {
	var dst struct {
		Filter       []entity.RowPredicate
		Unrestricted string
	}
	var n int
	dst, n = pairScope(rs) // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
	return len(dst.Filter) + n
}

func badMultiResultReturn(rs *entity.ReadScopeConfig) (struct {
	Filter       []entity.RowPredicate
	Unrestricted string
}, int) {
	return pairScope(rs) // want "converting ReadScopeConfig to another type bypasses readscopebuilder"
}
