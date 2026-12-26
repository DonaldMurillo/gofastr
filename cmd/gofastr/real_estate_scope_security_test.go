package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// realEstateApp boots the real-estate test app's entities on an in-memory
// database and migrates them.
func realEstateApp(t *testing.T) (*framework.App, *sql.DB) {
	t.Helper()
	spec, err := appspec.LoadAppSpec("../../internal/testapps/real-estate/gofastr.yml")
	if err != nil {
		t.Fatal(err)
	}
	database := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithDB(database))
	for _, declaration := range spec.Entities {
		config, err := declaration.Config()
		if err != nil {
			t.Fatal(err)
		}
		app.Entity(declaration.Name, config)
	}
	if err := framework.AutoMigrate(database, app.Registry); err != nil {
		t.Fatal(err)
	}
	return app, database
}

func listingID(index int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
}

func getAs(app *framework.App, caller context.Context, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(caller)
	response := httptest.NewRecorder()
	app.Router().ServeHTTP(response, request)
	return response
}

//gofastr:test-reads internal/testapps/real-estate/gofastr.yml
func TestPublicListingsOnlyActive(t *testing.T) {
	t.Parallel()
	app, database := realEstateApp(t)
	statuses := []string{"draft", "active", "pending", "sold", "rented", "withdrawn"}
	for index, status := range statuses {
		if _, err := database.Exec(`INSERT INTO properties (id, title, slug, property_type, listing_type, price, location, city, status) VALUES (?, ?, ?, 'house', 'sale', 1, 'Test location', 'Test city', ?)`, listingID(index), status, status, status); err != nil {
			t.Fatal(err)
		}
	}
	policy := access.NewRolePolicy()
	if err := policy.Grant("staff", "properties:write"); err != nil {
		t.Fatal(err)
	}
	reader := handler.SetUser(context.Background(), map[string]any{"id": "reader"})
	staff := access.WithRoles(access.WithPolicy(reader, policy), []string{"staff"})
	for name, caller := range map[string]context.Context{"anonymous": context.Background(), "reader": reader, "staff": staff} {
		t.Run(name, func(t *testing.T) {
			checkListingVisibility(t, app, name, caller, statuses)
		})
	}
}

// checkListingVisibility asserts staff see every listing in the list and
// by id, and everyone else sees only the active one.
func checkListingVisibility(t *testing.T, app *framework.App, name string, caller context.Context, statuses []string) {
	t.Helper()
	response := getAs(app, caller, "/properties")
	var envelope struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusOK {
		t.Fatalf("list = %d, %v: %s", response.Code, err, response.Body.String())
	}
	want := 1
	if name == "staff" {
		want = len(statuses)
	}
	if len(envelope.Data) != want {
		t.Errorf("%s sees %d listings; want %d", name, len(envelope.Data), want)
	}
	for index, status := range statuses {
		response := getAs(app, caller, "/properties/"+listingID(index))
		want := http.StatusNotFound
		if name == "staff" || status == "active" {
			want = http.StatusOK
		}
		if response.Code != want {
			t.Errorf("%s reads %s = %d; want %d: %s", name, status, response.Code, want, response.Body.String())
		}
	}
}
