package agentpermissions

import "github.com/DonaldMurillo/gofastr/core/datexport"

func registerData() {
	datexport.Register(datexport.DataExporter{
		Name: "agent_allow", Source: "agentpermissions", Table: "agent_allow",
		PrimaryKey: "company,agent,owner,generation,resource,action",
		Columns:    []string{"company", "agent", "owner", "generation", "resource", "action"},
	})
	datexport.Register(datexport.DataExporter{
		Name: "agent_events", Source: "agentpermissions", Table: "agent_events", PrimaryKey: "id",
		Columns: []string{"id", "company", "agent", "owner", "generation", "resource", "actor", "decision", "created", "previous", "current"},
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "agent_allow", Source: "agentpermissions", Table: "agent_allow",
		Column: "owner", Mode: datexport.EraseDelete,
	})
	for _, column := range []string{"owner", "actor"} {
		datexport.RegisterEraser(datexport.DataEraser{
			Name: "agent_events_" + column, Source: "agentpermissions", Table: "agent_events",
			Column: column, Mode: datexport.EraseAnonymize, ScrubColumns: []string{column},
		})
	}
}
