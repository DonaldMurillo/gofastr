package entities

import (
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// Job statuses, in the order the dispatch board shows them.
const (
	StatusScheduled  = "scheduled"
	StatusEnRoute    = "en_route"
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"
	StatusCancelled  = "cancelled"
)

// JobStatuses lists every status a job can hold.
var JobStatuses = []string{StatusScheduled, StatusEnRoute, StatusInProgress, StatusCompleted, StatusCancelled}

// RegisterAll registers the business entities with the app.
func RegisterAll(app *framework.App) {
	app.Entity("companies", companies())
	app.Entity("memberships", memberships())
	app.Entity("customers", perCompany("customers", customers()))
	app.Entity("sites", perCompany("sites", sites()))
	app.Entity("technicians", perCompany("technicians", technicians()))
	app.Entity("jobs", perCompany("jobs", jobs()))
	app.Entity("job_notes", perCompany("job_notes", jobNotes()))
	app.Entity("job_files", perCompany("job_files", jobFiles()))
	app.Entity("customer_emails", customerEmails())
}

// perCompany scopes an entity to the caller's company on every surface, gates
// each verb behind a permission and indexes the tenant column.
func perCompany(name string, cfg entity.EntityConfig) entity.EntityConfig {
	cfg.Scope = &entity.ScopeConfig{MultiTenant: true}
	cfg.Exposure = &entity.ExposureConfig{
		MCP: true,
		Access: entity.AccessControl{
			Read: name + ":read", Create: name + ":create", Update: name + ":write", Delete: name + ":delete",
		},
	}
	cfg.Indices = append(cfg.Indices, entity.Index{Columns: []string{"tenant_id", "created_at"}})
	return cfg
}

func customers() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "email", Type: schema.String, Max: ptr(200)},
			{Name: "phone", Type: schema.String, Max: ptr(50)},
			{Name: "notes", Type: schema.Text},
		},
		Relations: []entity.Relation{
			entity.HasMany("sites", "sites", "customer_id"),
			entity.HasMany("jobs", "jobs", "customer_id"),
		},
		SearchFields: []string{"name", "email", "phone", "notes"},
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
			{Name: "customer_id", Type: schema.Relation, To: "customers", Required: true},
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "address", Type: schema.String, Required: true, Max: ptr(300)},
			{Name: "access_notes", Type: schema.Text},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("customer", "customers", "customer_id"),
			entity.HasMany("jobs", "jobs", "site_id"),
		},
		SearchFields: []string{"name", "address"},
		Display: &entity.DisplayConfig{
			Singular: "Site", Plural: "Sites",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "customer_id", "address"},
			Fields:      map[string]entity.FieldDisplay{"customer_id": {Label: "Customer"}},
		},
	}
}

func technicians() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "phone", Type: schema.String, Max: ptr(50)},
			{Name: "skills", Type: schema.String, Max: ptr(300)},
			// user_id links the technician to a login. Only server code sets it.
			{Name: "user_id", Type: schema.String, ReadOnly: true},
		},
		Relations:    []entity.Relation{entity.HasMany("jobs", "jobs", "technician_id")},
		SearchFields: []string{"name", "skills"},
		Display: &entity.DisplayConfig{
			Singular: "Technician", Plural: "Technicians",
			TitleFields: []string{"name"},
			Columns:     []string{"name", "phone", "skills"},
			Fields:      map[string]entity.FieldDisplay{"user_id": {Omit: true}},
		},
	}
}

// JobStates are the moves a job can make between statuses.
var JobStates = entity.StatesConfig{
	Field:   "status",
	Initial: []string{StatusScheduled},
	Transitions: []entity.Transition{
		{Key: "dispatch", Label: "En route", From: []string{StatusScheduled}, To: StatusEnRoute},
		{Key: "start", Label: "Start work", From: []string{StatusScheduled, StatusEnRoute}, To: StatusInProgress},
		{Key: "complete", Label: "Complete", From: []string{StatusInProgress}, To: StatusCompleted, Stamp: "completed_at"},
		{Key: "cancel", Label: "Cancel job", From: []string{StatusScheduled, StatusEnRoute, StatusInProgress}, To: StatusCancelled, Variant: "danger", Permission: "jobs:cancel"},
	},
}

func jobs() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true, Max: ptr(200)},
			{Name: "description", Type: schema.Text},
			{Name: "customer_id", Type: schema.Relation, To: "customers", Required: true},
			{Name: "site_id", Type: schema.Relation, To: "sites"},
			{Name: "technician_id", Type: schema.Relation, To: "technicians"},
			{Name: "status", Type: schema.Enum, Values: JobStatuses, Default: StatusScheduled},
			{Name: "scheduled_for", Type: schema.Date},
			{Name: "work_summary", Type: schema.Text},
			{Name: "completed_at", Type: schema.Timestamp},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("customer", "customers", "customer_id"),
			entity.BelongsTo("site", "sites", "site_id"),
			entity.BelongsTo("technician", "technicians", "technician_id"),
			entity.HasMany("job_notes", "job_notes", "job_id"),
			entity.HasMany("job_files", "job_files", "job_id"),
		},
		SearchFields: []string{"title", "description", "work_summary"},
		States:       &JobStates,
		Display: &entity.DisplayConfig{
			Singular: "Job", Plural: "Jobs",
			TitleFields: []string{"title"},
			Columns:     []string{"title", "status", "customer_id", "technician_id", "scheduled_for"},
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
			{Name: "body", Type: schema.Text, Required: true},
		},
		Relations:    []entity.Relation{entity.BelongsTo("job", "jobs", "job_id").OnDeleteCascade()},
		SearchFields: []string{"body"},
		Display: &entity.DisplayConfig{
			Singular: "Note", Plural: "Notes",
			TitleFields: []string{"body"},
			Columns:     []string{"body", "job_id", "created_at"},
			Fields:      map[string]entity.FieldDisplay{"job_id": {Label: "Job"}},
		},
	}
}

func jobFiles() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "job_id", Type: schema.Relation, To: "jobs", Required: true},
			{Name: "kind", Type: schema.Enum, Values: []string{"photo", "signed_form"}, Default: "photo"},
			{Name: "caption", Type: schema.String, Max: ptr(200)},
			{Name: "file", Type: schema.File, Required: true},
		},
		Relations: []entity.Relation{entity.BelongsTo("job", "jobs", "job_id").OnDeleteCascade()},
		Display: &entity.DisplayConfig{
			Singular: "File", Plural: "Files",
			TitleFields: []string{"kind", "caption"},
			Columns:     []string{"kind", "caption", "file", "job_id", "created_at"},
			Fields:      map[string]entity.FieldDisplay{"job_id": {Label: "Job"}},
		},
	}
}

func ptr(f float64) *float64 { return &f }
