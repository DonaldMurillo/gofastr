// Package entities declares the data model.
package entities

import (
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
)

// Audited names the entities whose changes go to the audit log.
var Audited = []string{"jobs", "job_notes", "job_files", "customers", "sites", "technicians", "memberships", "emails"}

// Roles a member can hold.
var Roles = []string{"admin", "dispatcher", "technician"}

// RegisterAll registers every entity with the app.
func RegisterAll(app *framework.App) {
	app.Entity("companies", companies())
	app.Entity("memberships", memberships())
	app.Entity("invites", invites())
	app.Entity("customers", customers())
	app.Entity("sites", sites())
	app.Entity("technicians", technicians())
	app.Entity("jobs", jobs())
	app.Entity("job_notes", jobNotes())
	app.Entity("job_files", jobFiles())
	app.Entity("emails", emails())
}

// companies are the tenants. No generated route reaches them.
func companies() framework.EntityConfig {
	return framework.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true, Max: ptr(200.0)}},
		Exposure: &framework.ExposureConfig{CRUD: ptr(false)},
	}
}

// memberships put one user in one company. They pick the tenant, so they are not tenant-scoped.
func memberships() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String, Required: true},
			{Name: "company_id", Type: schema.Relation, To: "companies", Required: true},
			{Name: "role", Type: schema.Enum, Values: Roles, Required: true},
			{Name: "technician_id", Type: schema.UUID},
		},
		Indices:  []framework.Index{{Name: "memberships_user", Columns: []string{"user_id"}, Unique: true}},
		Exposure: &framework.ExposureConfig{CRUD: ptr(false)},
	}
}

// invites let someone join a company. Only the hash of the code is kept.
func invites() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "code_hash", Type: schema.String, Required: true},
			{Name: "company_id", Type: schema.Relation, To: "companies", Required: true},
			{Name: "role", Type: schema.Enum, Values: Roles, Required: true},
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200.0)},
			{Name: "expires_unix", Type: schema.Int, Required: true},
			{Name: "used_by", Type: schema.String},
		},
		Indices:  []framework.Index{{Name: "invites_code", Columns: []string{"code_hash"}, Unique: true}},
		Exposure: &framework.ExposureConfig{CRUD: ptr(false)},
	}
}

// access names the permissions a tenant entity's routes and MCP tools need.
func access(entity string) framework.AccessControl {
	return framework.AccessControl{
		Read:   entity + ":read",
		Create: entity + ":write",
		Update: entity + ":write",
		Delete: entity + ":write",
	}
}

func customers() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200.0)},
			{Name: "email", Type: schema.String, Max: ptr(254.0)},
			{Name: "phone", Type: schema.String, Max: ptr(40.0)},
			{Name: "created_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
			{Name: "updated_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
		},
		Relations: []framework.Relation{
			{Type: framework.RelHasMany, Name: "sites", Entity: "sites", ForeignKey: []string{"customer_id"}},
			{Type: framework.RelHasMany, Name: "jobs", Entity: "jobs", ForeignKey: []string{"customer_id"}},
		},
		SearchFields: []string{"name", "email", "phone"},
		Exposure:     &framework.ExposureConfig{CRUD: ptr(true), MCP: true, Access: access("customers")},
		Scope:        &framework.ScopeConfig{MultiTenant: true},
		Display: &framework.DisplayConfig{
			Singular: "Customer", Plural: "Customers",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "email", "phone"},
		},
	}
}

func sites() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200.0)},
			{Name: "address", Type: schema.String, Required: true, Max: ptr(400.0)},
			{Name: "customer_id", Type: schema.Relation, To: "customers", Required: true},
			{Name: "created_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
			{Name: "updated_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
		},
		Relations: []framework.Relation{
			{Type: framework.RelManyToOne, Name: "customer", Entity: "customers", ForeignKey: []string{"customer_id"}},
			{Type: framework.RelHasMany, Name: "jobs", Entity: "jobs", ForeignKey: []string{"site_id"}},
		},
		SearchFields: []string{"name", "address"},
		Exposure:     &framework.ExposureConfig{CRUD: ptr(true), MCP: true, Access: access("sites")},
		Scope:        &framework.ScopeConfig{MultiTenant: true},
		Display: &framework.DisplayConfig{
			Singular: "Site", Plural: "Sites",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "address", "customer_id"},
		},
	}
}

func technicians() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200.0)},
			{Name: "phone", Type: schema.String, Max: ptr(40.0)},
			{Name: "created_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
			{Name: "updated_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
		},
		Relations: []framework.Relation{
			{Type: framework.RelHasMany, Name: "jobs", Entity: "jobs", ForeignKey: []string{"technician_id"}},
		},
		SearchFields: []string{"name", "phone"},
		Exposure:     &framework.ExposureConfig{CRUD: ptr(true), MCP: true, Access: access("technicians")},
		Scope:        &framework.ScopeConfig{MultiTenant: true},
		Display: &framework.DisplayConfig{
			Singular: "Technician", Plural: "Technicians",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "phone"},
		},
	}
}

// jobAccess lets technicians update jobs without creating or deleting them.
func jobAccess() framework.AccessControl {
	a := access("jobs")
	a.Update = "jobs:update"
	return a
}

// JobStatuses lists every job status in board order.
var JobStatuses = []string{"scheduled", "en_route", "in_progress", "completed", "cancelled"}

// JobMoves are the status changes a job can go through.
var JobMoves = []framework.Transition{
	{Key: "dispatch", Label: "En route", From: []string{"scheduled"}, To: "en_route"},
	{Key: "start", Label: "Start work", From: []string{"scheduled", "en_route"}, To: "in_progress"},
	{Key: "complete", Label: "Complete", From: []string{"in_progress"}, To: "completed", Stamp: "completed_at"},
	{Key: "cancel", Label: "Cancel job", From: []string{"scheduled", "en_route", "in_progress"}, To: "cancelled", Variant: "danger", Permission: "jobs:write"},
}

func jobs() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true, Max: ptr(200.0)},
			{Name: "description", Type: schema.Text},
			{Name: "status", Type: schema.Enum, Values: JobStatuses, Default: "scheduled"},
			{Name: "customer_id", Type: schema.Relation, To: "customers", Required: true},
			{Name: "site_id", Type: schema.Relation, To: "sites"},
			{Name: "technician_id", Type: schema.Relation, To: "technicians"},
			{Name: "scheduled_for", Type: schema.Date},
			{Name: "completed_at", Type: schema.Timestamp},
			{Name: "created_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
			{Name: "updated_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp},
		},
		Relations: []framework.Relation{
			{Type: framework.RelManyToOne, Name: "customer", Entity: "customers", ForeignKey: []string{"customer_id"}},
			{Type: framework.RelManyToOne, Name: "site", Entity: "sites", ForeignKey: []string{"site_id"}},
			{Type: framework.RelManyToOne, Name: "technician", Entity: "technicians", ForeignKey: []string{"technician_id"}},
		},
		SearchFields: []string{"title", "description"},
		Exposure:     &framework.ExposureConfig{CRUD: ptr(true), MCP: true, Access: jobAccess()},
		Scope:        &framework.ScopeConfig{MultiTenant: true, SoftDelete: true},
		States: &framework.StatesConfig{
			Field:       "status",
			Initial:     []string{"scheduled"},
			Transitions: JobMoves,
		},
		Display: &framework.DisplayConfig{
			Singular: "Job", Plural: "Jobs",
			TitleFields: []string{"title"},
			Columns:     []string{"title", "status", "customer_id", "technician_id", "scheduled_for"},
			Facets:      []string{"status"},
		},
	}
}

// jobAttachment lets technicians add to a job, office staff remove, and nobody edit.
func jobAttachment(entity string) framework.AccessControl {
	return framework.AccessControl{Read: entity + ":read", Create: entity + ":create", Delete: entity + ":delete"}
}

// jobNotes are short remarks on a job.
func jobNotes() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "body", Type: schema.Text, Required: true, Max: ptr(4000.0)},
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
		},
		Relations: []framework.Relation{
			{Type: framework.RelManyToOne, Name: "job", Entity: "jobs", ForeignKey: []string{"job_id"}},
		},
		SearchFields: []string{"body"},
		Exposure:     &framework.ExposureConfig{CRUD: ptr(true), MCP: true, Access: jobAttachment("job_notes")},
		Scope:        &framework.ScopeConfig{MultiTenant: true},
		Display: &framework.DisplayConfig{
			Singular: "Note", Plural: "Notes",
			TitleFields: []string{"body"},
			Columns:     []string{"body", "job_id", "created_at"},
			NoBulk:      true,
		},
	}
}

// jobFiles are photos and signed forms attached to a job. The file bytes live in file storage.
func jobFiles() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200.0)},
			{Name: "kind", Type: schema.Enum, Values: []string{"photo", "signed_form"}, Default: "photo"},
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "file", Type: schema.File, Required: true},
		},
		Relations: []framework.Relation{
			{Type: framework.RelManyToOne, Name: "job", Entity: "jobs", ForeignKey: []string{"job_id"}},
		},
		Indices:  []framework.Index{{Name: "job_files_file", Columns: []string{"file"}, Unique: true}},
		Exposure: &framework.ExposureConfig{CRUD: ptr(true), MCP: true, Access: jobAttachment("job_files")},
		Scope:    &framework.ScopeConfig{MultiTenant: true},
		Display: &framework.DisplayConfig{
			Singular: "File", Plural: "Files",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "kind", "job_id", "file"},
			Facets:      []string{"kind"},
			NoBulk:      true,
		},
	}
}

// emails record each customer notice. Only the mail worker writes them; a blank write permission denies callers.
func emails() framework.EntityConfig {
	return framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "recipient", Type: schema.String, Max: ptr(254.0)},
			{Name: "subject", Type: schema.String, Required: true, Max: ptr(300.0)},
			{Name: "status", Type: schema.Enum, Values: []string{"queued", "sent", "failed", "skipped"}, Default: "queued"},
			{Name: "attempts", Type: schema.Int, Default: 0},
			{Name: "sent_at", Type: schema.Timestamp},
		},
		Relations: []framework.Relation{
			{Type: framework.RelManyToOne, Name: "job", Entity: "jobs", ForeignKey: []string{"job_id"}},
		},
		Indices:  []framework.Index{{Name: "emails_job", Columns: []string{"job_id"}, Unique: true}},
		Exposure: &framework.ExposureConfig{CRUD: ptr(true), Access: framework.AccessControl{Read: "emails:read"}},
		Scope:    &framework.ScopeConfig{MultiTenant: true},
		Display: &framework.DisplayConfig{
			Singular: "Email", Plural: "Emails",
			TitleFields: []string{"subject"},
			Columns:     []string{"subject", "recipient", "status", "attempts", "sent_at"},
			Facets:      []string{"status"},
			NoBulk:      true,
		},
	}
}

func ptr[T any](v T) *T { return &v }
