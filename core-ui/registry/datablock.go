package registry

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type dataBlock struct {
	id string
	fn func() []byte
}

const dataBlockIDPattern = `^gofastr-[a-z0-9-]{1,56}$`

func isValidDataBlockID(id string) bool {
	rest, ok := strings.CutPrefix(id, "gofastr-")
	if !ok || len(rest) == 0 || len(rest) > 56 {
		return false
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

var (
	dataBlocks           = map[string]dataBlock{}
	reservedDataBlockIDs = map[string]bool{
		"gofastr-signals": true, "gofastr-signals-partial": true,
		"gofastr-signals-page":    true,
		"gofastr-runtime-modules": true, "gofastr-behaviors": true,
		"gofastr-root-runtime-modules": true, "gofastr-root-behaviors": true,
		"gofastr-compute-assets": true, "gofastr-catalog": true,
		"gofastr-routes": true, "gofastr-embed-root": true,
		"gofastr-embed-navigation-error": true, "gofastr-strings": true,
		"gofastr-locales": true,
	}
)

// RegisterDataBlock registers fn, run at render time, as the JSON source of block id.
func RegisterDataBlock(id string, fn func() []byte) {
	if !isValidDataBlockID(id) {
		panic(fmt.Sprintf("registry.RegisterDataBlock: id %q must match %s — it is an element id the runtime looks up", id, dataBlockIDPattern))
	}
	if fn == nil {
		panic("registry.RegisterDataBlock(" + id + "): fn must be non-nil")
	}
	mu.Lock()
	defer mu.Unlock()
	if reservedDataBlockIDs[id] {
		panic("registry.RegisterDataBlock(" + id + "): the id belongs to a block the kernel or the host emits itself")
	}
	if _, dup := dataBlocks[id]; dup {
		panic("registry.RegisterDataBlock(" + id + "): registered twice")
	}
	dataBlocks[id] = dataBlock{id: id, fn: fn}
}

// DataBlocksHTML renders every registered data block as inert JSON script elements.
func DataBlocksHTML() string {
	Prepare()
	mu.Lock()
	blocks := make([]dataBlock, 0, len(dataBlocks))
	for _, id := range slices.Sorted(maps.Keys(dataBlocks)) {
		blocks = append(blocks, dataBlocks[id])
	}
	mu.Unlock()
	var b strings.Builder
	for _, blk := range blocks {
		buf := blk.fn()
		if buf == nil {
			continue
		}
		b.WriteString(`<script type="application/json" id="` + blk.id + `">`)
		b.WriteString(strings.ReplaceAll(string(buf), `<`, `\u003c`))
		b.WriteString(`</script>`)
	}
	return b.String()
}
