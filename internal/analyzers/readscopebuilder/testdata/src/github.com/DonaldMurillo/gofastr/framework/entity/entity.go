package entity

type RowPredicate struct {
	Field string
	Op    string
	Value string
}

type ReadScopeConfig struct {
	Filter       []RowPredicate
	Unrestricted string
}

type ExposureConfig struct {
	ReadScope *ReadScopeConfig
}

type EntityConfig struct {
	Exposure *ExposureConfig
}

type Entity struct {
	Config EntityConfig
}
