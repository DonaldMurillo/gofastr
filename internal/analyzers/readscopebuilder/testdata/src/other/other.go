package other

import "github.com/DonaldMurillo/gofastr/framework/entity"

func inspectOutsideCrud(ent *entity.Entity) int {
	return len(ent.Config.Exposure.ReadScope.Filter)
}
