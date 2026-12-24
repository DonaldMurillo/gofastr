// Package shop declares what the programs under refused try to use.
package shop

type Order struct {
	Total string `json:"total"`
}

func (Order) SQL() string { return `SELECT total FROM orders WHERE id = $1` }

type totals struct{ Total string }

var _ totals

type Bill struct{ OrderID string }
