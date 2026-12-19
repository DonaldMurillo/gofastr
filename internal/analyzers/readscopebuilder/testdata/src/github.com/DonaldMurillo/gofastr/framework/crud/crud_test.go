package crud

import "github.com/DonaldMurillo/gofastr/framework/entity"

func testHelperBypass(ent *entity.Entity) int {
	return len(ent.Config.Exposure.ReadScope.Filter)
}
