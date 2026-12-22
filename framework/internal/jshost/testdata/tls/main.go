// Command tls starts an app whose configuration no JavaScript host can serve.
package main

import (
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/framework"
)

func main() {
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{TLS: &framework.TLSConfig{CertFile: "a.pem", KeyFile: "a.key"}}))
	fmt.Println(app.Start(":0"))
	os.Exit(1)
}
