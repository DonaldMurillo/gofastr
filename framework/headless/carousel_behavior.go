package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// CarouselBehaviorName is the runtime module that binds the carousel's data-hui-* hooks.
const CarouselBehaviorName = "headless-carousel"

var ensureCarouselBehaviorOnce sync.Once

func ensureCarouselBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureCarouselBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(CarouselBehaviorName, behaviorsFS.MustString("carousel.js"),
			uiregistry.Markers("[data-hui-carousel]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-carousel-rotate-ms]"))
	})
}
