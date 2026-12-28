package builtins

// Write, Edit, Bash and WebFetch are the exported aliases of the built-in tool implementations.
type (
	Write    = writeImpl
	Edit     = editImpl
	Bash     = bashImpl
	WebFetch = webFetchImpl
)
