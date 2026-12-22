package entities

import (
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// companies are the tenants. Only server code reads or writes them.
func companies() entity.EntityConfig {
	off := false
	return entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true, Max: ptr(200)}},
		Exposure: &entity.ExposureConfig{CRUD: &off},
	}
}

// memberships tie one user to one company and hold the user's role there.
func memberships() entity.EntityConfig {
	off := false
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String, Required: true, Unique: true},
			{Name: "email", Type: schema.String, Required: true},
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "role", Type: schema.Enum, Values: []string{"admin", "dispatcher", "technician"}, Required: true},
		},
		Scope:    &entity.ScopeConfig{MultiTenant: true},
		Exposure: &entity.ExposureConfig{CRUD: &off},
	}
}

// customerEmails record what was sent to customers. The API can read them;
// with no create, update or delete permission named, only server code writes.
func customerEmails() entity.EntityConfig {
	cfg := perCompany("customer_emails", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "recipient", Type: schema.String, Required: true},
			{Name: "subject", Type: schema.String, Required: true},
			{Name: "body", Type: schema.Text, Required: true},
			{Name: "status", Type: schema.Enum, Values: []string{"queued", "sent", "failed"}, Default: "queued"},
			{Name: "attempts", Type: schema.Int, Default: 0},
			{Name: "last_error", Type: schema.String},
			{Name: "sent_at", Type: schema.Timestamp},
		},
		Relations: []entity.Relation{entity.BelongsTo("job", "jobs", "job_id").OnDeleteCascade()},
		Display: &entity.DisplayConfig{
			Singular: "Email", Plural: "Emails", NoBulk: true, NoDuplicate: true,
			TitleFields: []string{"subject"},
			Columns:     []string{"subject", "recipient", "status", "attempts", "sent_at"},
			Facets:      []string{"status"},
			Fields:      map[string]entity.FieldDisplay{"job_id": {Label: "Job"}},
		},
	})
	cfg.Exposure.Access = entity.AccessControl{Read: "customer_emails:read"}
	return cfg
}
