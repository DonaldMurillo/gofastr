package webhookapi

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/deploy"
)

func TestAPIAsksItsManagerAboutTheDeployShape(t *testing.T) {
	m := webhook.New(webhook.NewMemoryStore(), webhook.Options{Scoped: true})
	api, err := New(Config{Manager: m, Events: catalog, SkipReauthorization: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := api.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("an API over the memory store on 2 replicas: %+v", got)
	}
}
