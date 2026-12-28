package analyzers

import (
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/contractsrun"
)

func init() {
	contractsrun.DevPipeline = contractsrun.RunPipeline
	contractsrun.DevApply = func(rep *contracts.Report, ruleID string) ([]contracts.Diagnostic, error) {
		return rep.Only(ruleID).Apply()
	}
}
