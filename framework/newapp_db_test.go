package framework

import "testing"

// NewApp gives WithDB's database to the entity registry, so an entity
// registered without a DB of its own uses the app's.
func TestNewAppGivesTheRegistryItsDB(t *testing.T) {
	db := sqliteFileDB(t)
	if got := NewApp(WithoutDefaultMiddleware(), WithDB(db)).Registry.db; got != db {
		t.Fatalf("Registry.db = %v, want the app's database", got)
	}
	if got := NewApp(WithoutDefaultMiddleware()).Registry.db; got != nil {
		t.Fatalf("Registry.db without WithDB = %v, want nil", got)
	}
}
