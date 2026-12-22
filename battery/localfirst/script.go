package localfirst

import (
	_ "embed"
	"fmt"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

//go:embed client.js
var clientJS string

func (b *Battery) addScript() error {
	js := []byte(strings.Replace(clientJS, "EVERY_MS", strconv.FormatInt(b.cfg.Every.Milliseconds(), 10), 1))
	b.app.Router().Get(Path+"/client.js", uihost.ScriptHandler(js))
	if err := b.host.RegisterExternalScript(uihost.ScriptURL(Path+"/client.js", js)); err != nil {
		return fmt.Errorf("localfirst: %w", err)
	}
	return nil
}
