package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/entities"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/orderactions"
)

func (s *shop) filledOrder(quantity string) string {
	s.t.Helper()
	id := s.order("5", "2.5")
	s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(id, s.product("Wireless Headphones"), quantity))
	return id
}

func (s *shop) ordersStored() int {
	s.t.Helper()
	_, _, raw := s.do("GET", "/api/orders?limit=100", "")
	return strings.Count(raw, `"orderNumber"`)
}

func (s *shop) orderAgain(id string) (made, page string) {
	s.t.Helper()
	req, err := http.NewRequest("POST", s.base+"/orders/"+id+"/again", nil)
	if err != nil {
		s.t.Fatal(err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	made = strings.TrimSuffix(strings.TrimPrefix(resp.Request.URL.Path, "/orders/"), "/receipt")
	if err != nil || resp.StatusCode != http.StatusOK || made == id || made == "" {
		s.t.Fatalf("ordering again = %d at %s (%v), want the new order's receipt", resp.StatusCode, resp.Request.URL, err)
	}
	return made, string(body)
}

func answers(t *testing.T, client *http.Client, method, url, body string, status int, says string) {
	t.Helper()
	if code, got := e2eDo(t, client, method, url, body); code != status || !strings.Contains(got, says) {
		t.Errorf("%s %s = %d, want %d and %q: %.300s", method, url, code, status, says, got)
	}
}

func TestOrderAgainCopiesTheOrderAtTodaysPrice(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	id := s.filledOrder("2")
	admin, headphones := relRedAdmin(t, s.base), s.base+"/api/products/"+s.product("Wireless Headphones")["id"].(string)
	answers(t, admin, "PATCH", headphones, `{"price":"10"}`, http.StatusOK, "")
	made, page := s.orderAgain(id)
	if !strings.Contains(page, "Your new order is placed") {
		t.Error("the new receipt does not say an order was placed")
	}
	row := s.must(http.StatusOK, "GET", "/api/orders/"+made, "")
	if s.money(row["total"]).Cmp(s.money("20")) != 0 || row["status"] != "pending" || row["customerName"] != "Integrity" {
		t.Errorf("the new order = %v, want a pending 20 for Integrity", row)
	}
	answers(t, admin, "PATCH", headphones, `{"status":"archived"}`, http.StatusOK, "")
	answers(t, s.client, "POST", s.base+"/orders/"+id+"/again", "", http.StatusConflict, "Wireless Headphones is no longer for sale")
	answers(t, admin, "DELETE", headphones, "", http.StatusNoContent, "")
	answers(t, s.client, "POST", s.base+"/orders/"+id+"/again", "", http.StatusConflict, "Wireless Headphones is no longer for sale")
	if n := s.ordersStored(); n != 2 {
		t.Errorf("%d orders stored, want 2: a refused copy left its order", n)
	}
}

func TestOnlyItsOwnerActsOnAnOrder(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	id := s.filledOrder("2")
	other := otherCustomer(t, s.base)
	for _, path := range []string{"/again", "/receipt/mail"} {
		answers(t, other, "POST", s.base+"/orders/"+id+path, "", http.StatusNotFound, "")
		answers(t, &http.Client{}, "POST", s.base+"/orders/"+id+path, "", http.StatusUnauthorized, "")
	}
}

func TestTheReceiptGoesToTheAccountThatOrdered(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	base, logFile := bootStorefrontLogged(t)
	s := &shop{t: t, base: base, client: e2eAuthedClient(t, base)}
	id := s.filledOrder("2")
	if code, body := e2eDo(t, s.client, "POST", base+"/orders/"+id+"/receipt/mail", ""); code != http.StatusNoContent {
		t.Fatalf("asking for the mail = %d: %.200s", code, body)
	}
	var mail string
	for deadline := time.Now().Add(10 * time.Second); mail == "" && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		log, err := os.ReadFile(logFile)
		if err != nil {
			t.Fatal(err)
		}
		_, mail, _ = strings.Cut(string(log), "========== EMAIL ==========")
	}
	for _, want := range []string{"To:      e2e-guard@shop.test", "2 x Wireless Headphones: 159.98", "Total: 167.48"} {
		if !strings.Contains(mail, want) {
			t.Errorf("the mail lacks %q:\n%s", want, mail)
		}
	}
	accepted := 1
	for range 2 * mailsPerMinute {
		switch code, body := e2eDo(t, s.client, "POST", base+"/orders/"+id+"/receipt/mail", ""); code {
		case http.StatusTooManyRequests:
		case http.StatusNoContent:
			accepted++
		default:
			t.Errorf("asking again while the mail waits = %d: %.200s", code, body)
		}
	}
	if accepted != mailsPerMinute {
		t.Errorf("%d requests for mail were accepted at once, want %d", accepted, mailsPerMinute)
	}
}

func TestAReceiptWaitsInTheQueueOnce(t *testing.T) {
	t.Parallel()
	app, db := entitiesOnly(t)
	mail := orderactions.MailReceipt(entities.Needs)
	ctx, id := emptyOrder(t, app)
	for range 3 {
		if _, err := mail(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	var waiting int
	if err := db.QueryRow(`SELECT count(*) FROM queue_jobs`).Scan(&waiting); err != nil || waiting != 1 {
		t.Errorf("%d mails wait for one order (%v), want 1", waiting, err)
	}
}

func TestAnOrderWithoutItemsGetsNoMail(t *testing.T) {
	t.Parallel()
	app, _ := entitiesOnly(t)
	n, q, sent := needs.New(app, app.DB, app.Registry), &oneJob{}, 0
	n.UseQueue(q)
	n.Sender("email", func(context.Context, orderactions.Mail) error { sent++; return nil })
	mail := orderactions.MailReceipt(n)
	ctx, id := emptyOrder(t, app)
	if err := n.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := mail(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := q.run(context.Background(), q.payload); err != nil || sent != 0 {
		t.Errorf("the job sent %d mails (%v), want none and no error", sent, err)
	}
}

// oneJob keeps the last job put in it.
type oneJob struct {
	payload []byte
	run     func(context.Context, []byte) error
}

func (q *oneJob) Put(_ context.Context, _ *sql.Tx, j needs.Queued) error {
	q.payload = j.Payload
	return nil
}

func (q *oneJob) Run(_ string, run func(context.Context, []byte) error) { q.run = run }

func entitiesOnly(t *testing.T) (*framework.App, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/shop.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	app := framework.NewApp(framework.WithDB(db))
	entities.RegisterAll(app)
	return app, db
}

func emptyOrder(t *testing.T, app *framework.App) (ctx context.Context, id string) {
	t.Helper()
	if err := errors.Join(registerAuth(app, app.DB), framework.AutoMigrate(app.DB, app.Registry), entities.Needs.Check(context.Background())); err != nil {
		t.Fatal(err)
	}
	orders, err := app.CrudHandler("orders")
	if err != nil {
		t.Fatal(err)
	}
	ctx = handler.SetUser(context.Background(), &auth.BasicUser{ID: "ann", Roles: []string{"user"}})
	row, err := orders.CreateOne(ctx, map[string]any{"customer_name": "Ann", "customer_email": "ann@shop.test"})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, row["id"].(string)
}
