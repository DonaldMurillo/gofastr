package schema

type FieldType int

const (
	String FieldType = iota
	Int
	Bool
)

type AutoGenerate int

const (
	None AutoGenerate = iota
	UUID
)

// An unexported constant is not part of the closed set.
const internalOnly FieldType = 99
