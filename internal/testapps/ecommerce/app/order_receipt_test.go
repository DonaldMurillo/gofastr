package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/entities"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/orderactions"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/ordertotals"
)

func TestReceiptIsTheOwnersAlone(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	id := s.order("5", "2.5")
	s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(id, s.product("Wireless Headphones"), "2"))
	url := s.base + "/orders/" + id + "/receipt"
	code, page := e2eDo(t, s.client, "GET", url, "")
	for _, want := range []string{"Wireless Headphones", "79.99", "159.98", "167.48", "Integrity"} {
		if code != http.StatusOK || !strings.Contains(page, want) {
			t.Errorf("the owner's receipt = %d without %q", code, want)
		}
	}
	for who, client := range map[string]*http.Client{"another customer": otherCustomer(t, s.base), "a signed-out visitor": {}} {
		if code, page := e2eDo(t, client, "GET", url, ""); code != http.StatusNotFound || strings.Contains(page, "Integrity") {
			t.Errorf("%s reads the receipt: %d", who, code)
		}
	}
}

func otherCustomer(t *testing.T, base string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	for _, path := range []string{"/auth/register", "/auth/login"} {
		if code, body := e2eDo(t, client, "POST", base+path, `{"email":"other@shop.test","password":"other-pw-12345"}`); code >= 400 {
			t.Fatalf("POST %s = %d: %.200s", path, code, body)
		}
	}
	return client
}

// An order's own answer shows the totals its write stored.
func TestOrderResponseCarriesTheNewTotal(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	id := s.order("5", "2.5")
	row := s.must(http.StatusOK, "PATCH", "/api/orders/"+id, `{"tax":"7.25"}`)
	if got := s.money(row["total"]); got.Cmp(s.money("9.75")) != 0 {
		t.Errorf("the response to a tax change says the total is %s, want 9.75", got.FloatString(2))
	}
}

// What the order code can touch, and what each write sets off. A change to
// this list is a change to what a customer's request can reach.
func TestWhatTheOrderCodeCanReach(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/reach.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app := framework.NewApp(framework.WithDB(db))
	entities.RegisterAll(app)
	ordertotals.ReceiptPage(entities.Needs)
	orderactions.OrderAgain(entities.Needs)
	orderactions.MailReceipt(entities.Needs)
	if err := errors.Join(registerAuth(app, db), framework.AutoMigrate(db, app.Registry), entities.Needs.Check(context.Background())); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for _, site := range entities.Needs.Sites() {
		fmt.Fprintf(&got, "%s %s\n", site.Kind, site.Name)
		for _, e := range site.Effects {
			fmt.Fprintf(&got, "\t%s %s %s\n", e.Verb, e.Table+e.To, strings.Join(e.Columns, ","))
			for _, then := range e.Then {
				fmt.Fprintf(&got, "\t\tthen %s\n", then)
			}
		}
	}
	const money = "\tread orders \n\tread order_items \n\twrite orders subtotal,total\n"
	const pricing = "\tread order_items \n\tread products \n\twrite order_items unit_price,total_price,product_name\n"
	want := "after create orders\n" + money +
		"after update orders\n" + money +
		"after create order_items\n" + pricing + money +
		"after update order_items\n" + pricing + money +
		"after delete order_items\n" + money +
		"page /orders/:id/receipt\n\tread as caller orders \n\tread as caller order_items \n" +
		"action order again\n\tread as caller orders \n\tread as caller order_items \n" +
		"\tcreate as caller orders customer_name,customer_email,customer_phone,shipping_address,billing_address\n\t\tthen after create orders\n" +
		"\tcreate as caller order_items order_id,product_id,quantity\n\t\tthen after create order_items\n" +
		"job mail receipt\n\tread auth_users \n\tread order_items \n\tread orders \n\tsend email \n" +
		"action mail receipt\n\tread as caller orders \n\tenqueue mail receipt \n\t\tthen job mail receipt\n"
	if got.String() != want {
		t.Errorf("the order code reaches\n%s\nwant\n%s", got.String(), want)
	}
}
