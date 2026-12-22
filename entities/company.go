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
