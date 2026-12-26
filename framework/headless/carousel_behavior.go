package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var carouselJS = behaviorsFS.MustString("carousel.js")

// CarouselBehaviorName is the runtime module that binds the carousel's data-hui-* hooks.
const CarouselBehaviorName = "headless-carousel"

var _ = uiregistry.RegisterBehavior(CarouselBehaviorName, carouselJS,
	uiregistry.Markers("[data-hui-carousel]"))
