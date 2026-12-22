// Package entities declares the data model of the field-service platform.
package entities

import (
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Job states, in the order the dispatch board shows them.
const (
	StatusNew        = "new"
	StatusScheduled  = "scheduled"
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"
	StatusCancelled  = "cancelled"
)

// JobStatuses lists every job state in board order.
var JobStatuses = []string{StatusNew, StatusScheduled, StatusInProgress, StatusCompleted, StatusCancelled}

// Delivery states of an email.
const (
	EmailQueued   = "queued"
	EmailRetrying = "retrying"
	EmailSent     = "sent"
	EmailFailed   = "failed"
)

// Roles a member can hold in a company.
const (
	RoleAdmin      = "admin"
	RoleDispatcher = "dispatcher"
	RoleTechnician = "technician"
)

// Roles lists every role a member can hold.
var Roles = []string{RoleAdmin, RoleDispatcher, RoleTechnician}

// RegisterAll registers all entity definitions with the app.
func RegisterAll(app *framework.App) {
	app.Entity("companies", companies())
	app.Entity("memberships", memberships())
	app.Entity("customers", customers())
	app.Entity("sites", sites())
	app.Entity("technicians", technicians())
	app.Entity("invites", invites())
	app.Entity("jobs", jobs())
	app.Entity("job_notes", jobNotes())
	app.Entity("attachments", attachments())
	app.Entity("emails", emails())
}

// companies are the tenants. No route or tool reads this table.
func companies() entity.EntityConfig {
	return entity.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true, Max: ptr(200)}},
		Exposure: &entity.ExposureConfig{CRUD: new(false)},
	}
}

// memberships tie one account to one company. Only server code creates them.
func memberships() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "user_id", Type: schema.String, Required: true, Unique: true, ReadOnly: true},
			{Name: "email", Type: schema.String, Required: true, ReadOnly: true},
			{Name: "role", Type: schema.Enum, Values: Roles, Required: true},
		},
		Scope:    perCompany(),
		Exposure: &entity.ExposureConfig{CRUD: new(false)},
	}
}

// invites let an admin add someone. The code itself is never stored.
func invites() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "code_hash", Type: schema.String, Required: true, Unique: true, Hidden: true},
			{Name: "role", Type: schema.Enum, Values: Roles, Required: true},
			{Name: "technician_id", Type: schema.Relation, To: "technicians"},
			{Name: "expires_at", Type: schema.Timestamp, Required: true},
			{Name: "used_at", Type: schema.Timestamp},
		},
		Relations: []entity.Relation{entity.BelongsTo("technician", "technicians", "technician_id")},
		Scope:     perCompany(),
		Exposure:  &entity.ExposureConfig{CRUD: new(false)},
	}
}

func customers() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "email", Type: schema.String, Max: ptr(254), Pattern: `^$|^[^@\s,<>]+@[^@\s,<>]+$`},
			{Name: "phone", Type: schema.String, Max: ptr(40)},
		},
		Relations: []entity.Relation{
			entity.HasMany("sites", "sites", "customer_id"),
			entity.HasMany("jobs", "jobs", "customer_id"),
		},
		SearchFields: []string{"name", "email", "phone"},
		Scope:        perCompany(),
		Exposure:     exposed("customers"),
		Display: &entity.DisplayConfig{
			Singular: "Customer", Plural: "Customers",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "email", "phone"},
		},
	}
}

func sites() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "address", Type: schema.String, Required: true, Max: ptr(400)},
			{Name: "customer_id", Type: schema.Relation, To: "customers", Required: true},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("customer", "customers", "customer_id"),
			entity.HasMany("jobs", "jobs", "site_id"),
		},
		SearchFields: []string{"name", "address"},
		Scope:        perCompany(),
		Exposure:     exposed("sites"),
		Display: &entity.DisplayConfig{
			Singular: "Site", Plural: "Sites",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "address", "customer_id"},
			Fields:      map[string]entity.FieldDisplay{"customer_id": {Label: "Customer"}},
		},
	}
}

func technicians() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "phone", Type: schema.String, Max: ptr(40)},
			{Name: "skills", Type: schema.String, Max: ptr(400)},
			{Name: "user_id", Type: schema.String, ReadOnly: true},
		},
		Relations:    []entity.Relation{entity.HasMany("jobs", "jobs", "technician_id")},
		SearchFields: []string{"name", "skills"},
		Scope:        perCompany(),
		Exposure:     exposed("technicians"),
		Display: &entity.DisplayConfig{
			Singular: "Technician", Plural: "Technicians",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "phone", "skills"},
			Fields:      map[string]entity.FieldDisplay{"user_id": {Omit: true}},
		},
	}
}

func jobs() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "description", Type: schema.Text},
			{Name: "status", Type: schema.Enum, Values: JobStatuses, Default: StatusNew},
			{Name: "customer_id", Type: schema.Relation, To: "customers", Required: true},
			{Name: "site_id", Type: schema.Relation, To: "sites"},
			{Name: "technician_id", Type: schema.Relation, To: "technicians"},
			{Name: "scheduled_for", Type: schema.Date},
			{Name: "completed_at", Type: schema.Timestamp},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("customer", "customers", "customer_id"),
			entity.BelongsTo("site", "sites", "site_id"),
			entity.BelongsTo("technician", "technicians", "technician_id"),
			entity.HasMany("notes", "job_notes", "job_id"),
			entity.HasMany("attachments", "attachments", "job_id"),
		},
		SearchFields: []string{"title", "description"},
		States: &entity.StatesConfig{
			Field:   "status",
			Initial: []string{StatusNew},
			Transitions: []entity.Transition{
				{Key: "schedule", Label: "Schedule", From: []string{StatusNew}, To: StatusScheduled, Permission: "jobs:dispatch"},
				{Key: "start", Label: "Start", From: []string{StatusScheduled}, To: StatusInProgress},
				{Key: "complete", Label: "Complete", From: []string{StatusInProgress}, To: StatusCompleted, Stamp: "completed_at"},
				{Key: "cancel", Label: "Cancel job", From: []string{StatusNew, StatusScheduled, StatusInProgress}, To: StatusCancelled, Variant: "danger", Permission: "jobs:dispatch"},
			},
		},
		Scope:    perCompany(),
		Exposure: exposed("jobs"),
		Display: &entity.DisplayConfig{
			Singular: "Job", Plural: "Jobs",
			TitleFields: []string{"title"},
			Columns:     []string{"title", "status", "customer_id", "site_id", "technician_id", "scheduled_for"},
			Facets:      []string{"status"},
			Fields: map[string]entity.FieldDisplay{
				"customer_id":   {Label: "Customer"},
				"site_id":       {Label: "Site"},
				"technician_id": {Label: "Technician"},
			},
		},
	}
}

func jobNotes() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "body", Type: schema.Text, Required: true, Max: ptr(4000)},
		},
		Relations:    []entity.Relation{entity.BelongsTo("job", "jobs", "job_id")},
		SearchFields: []string{"body"},
		Scope:        perCompany(),
		Exposure:     exposed("job_notes"),
		Display: &entity.DisplayConfig{
			Singular: "Note", Plural: "Notes",
			TitleFields: []string{"body"},
			Columns:     []string{"body", "job_id", "created_at"},
			Fields:      map[string]entity.FieldDisplay{"job_id": {Label: "Job"}, "body": {Label: "Note"}},
		},
	}
}

// attachments are photos and signed forms. The bytes live in file storage.
func attachments() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "kind", Type: schema.Enum, Values: []string{"photo", "signed_form"}, Default: "photo"},
			{Name: "caption", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "file", Type: schema.File, Required: true},
		},
		Relations: []entity.Relation{entity.BelongsTo("job", "jobs", "job_id")},
		Scope:     perCompany(),
		Exposure:  exposed("attachments"),
		Display: &entity.DisplayConfig{
			Singular: "File", Plural: "Files",
			TitleFields: []string{"caption"},
			Columns:     []string{"caption", "kind", "file", "job_id", "created_at"},
			Fields:      map[string]entity.FieldDisplay{"job_id": {Label: "Job"}},
		},
	}
}

// emails is the record of what was sent to customers. The office can read it;
// only server code writes it.
func emails() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "recipient", Type: schema.String, Required: true, Max: ptr(254)},
			{Name: "subject", Type: schema.String, Required: true, Max: ptr(400)},
			{Name: "text_body", Type: schema.Text},
			{Name: "html_body", Type: schema.Text},
			{Name: "status", Type: schema.Enum, Values: []string{EmailQueued, EmailRetrying, EmailSent, EmailFailed}, Default: EmailQueued},
			{Name: "attempts", Type: schema.Int, Default: 0},
			{Name: "last_error", Type: schema.Text},
			{Name: "sent_at", Type: schema.Timestamp},
		},
		Relations: []entity.Relation{entity.BelongsTo("job", "jobs", "job_id")},
		Scope:     perCompany(),
		Exposure:  &entity.ExposureConfig{Access: entity.AccessControl{Read: "emails:read"}},
		Display: &entity.DisplayConfig{
			Singular: "Email", Plural: "Emails",
			TitleFields: []string{"subject"},
			Columns:     []string{"subject", "recipient", "status", "attempts", "sent_at"},
			NoBulk:      true, NoDuplicate: true,
		},
	}
}

func perCompany() *entity.ScopeConfig { return &entity.ScopeConfig{MultiTenant: true} }

// exposed opens an entity over HTTP and MCP behind one permission per verb.
func exposed(name string) *entity.ExposureConfig {
	return &entity.ExposureConfig{MCP: true, Access: entity.AccessControl{
		Read: name + ":read", Create: name + ":create", Update: name + ":update", Delete: name + ":delete",
	}}
}

func ptr(f float64) *float64 { return &f }
