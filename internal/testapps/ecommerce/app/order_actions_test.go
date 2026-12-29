package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/entities"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/orderactions"
	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/ordertotals"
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

// shop drives one booted storefront as one signed-in customer. The
// order hooks in entities/order_totals_hooks.go are what these tests
// pin, so every call goes through the REST surface a client uses.
type shop struct {
	t      *testing.T
	base   string
	client *http.Client
}

func newShop(t *testing.T) *shop {
	t.Helper()
	base := bootSeededStorefront(t)
	return &shop{t: t, base: base, client: e2eAuthedClient(t, base)}
}

// do sends a JSON request (the transition routes need the JSON content
// type even with no body) and decodes the "data" envelope with
// UseNumber, so a large money value reads back digit for digit.
func (s *shop) do(method, path, body string) (int, map[string]any, string) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.base+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Data map[string]any `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	_ = dec.Decode(&env) //gofastr:allow(discardeddecode) error bodies carry no data envelope; callers check the status first
	return resp.StatusCode, env.Data, string(raw)
}

// must runs a request that has to answer want and returns its row.
func (s *shop) must(want int, method, path, body string) map[string]any {
	s.t.Helper()
	code, row, raw := s.do(method, path, body)
	if code != want {
		s.t.Fatalf("%s %s %s = %d, want %d; body=%.400s", method, path, body, code, want, raw)
	}
	return row
}

// product returns the first catalog row whose name is name.
func (s *shop) product(name string) map[string]any {
	s.t.Helper()
	code, _, raw := s.do("GET", "/api/products?limit=100", "")
	var list struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &list); err != nil || code != http.StatusOK {
		s.t.Fatalf("GET /api/products = %d (%v): %.300s", code, err, raw)
	}
	for _, p := range list.Data {
		if p["name"] == name {
			return p
		}
	}
	s.t.Fatalf("no product named %q in the catalog", name)
	return nil
}

// order creates an order with the given tax and shipping and returns
// its id.
func (s *shop) order(tax, shipping string) string {
	s.t.Helper()
	row := s.must(http.StatusCreated, "POST", "/api/orders", fmt.Sprintf(
		`{"customerName":"Integrity","customerEmail":"integrity@shop.test","subtotal":"0","total":"0","tax":%q,"shippingCost":%q}`, tax, shipping))
	return fmt.Sprint(row["id"])
}

// itemBody is an order_items create body.
func itemBody(orderID string, product map[string]any, quantity string) string {
	return fmt.Sprintf(`{"orderId":%q,"productId":%q,"productName":%q,"quantity":%s}`,
		orderID, product["id"], product["name"], quantity)
}

// money reads a decimal off the wire exactly.
func (s *shop) money(v any) *big.Rat {
	s.t.Helper()
	r, ok := new(big.Rat).SetString(fmt.Sprint(v))
	if !ok {
		s.t.Fatalf("money value %v does not parse", v)
	}
	return r
}

// TestOrderTotalIsExactOrRefused: an order total is subtotal + tax +
// shipping_cost to the cent, or the write is refused and rolled back.
// SQLite stores a decimal as a float, exact to 15 significant digits;
// a SUM past that used to store a drifted total (39990000000000008 for
// 39990000000000005.01) that the API then served.
func TestOrderTotalIsExactOrRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	headphones := s.product("Wireless Headphones") // 79.99

	exact := func(orderID string) {
		t.Helper()
		order := s.must(http.StatusOK, "GET", "/api/orders/"+orderID, "")
		want := new(big.Rat).Add(s.money(order["subtotal"]), s.money(order["tax"]))
		want.Add(want, s.money(order["shippingCost"]))
		if got := s.money(order["total"]); got.Cmp(want) != 0 {
			t.Errorf("order total %v, want subtotal %v + tax %v + shipping %v = %s",
				order["total"], order["subtotal"], order["tax"], order["shippingCost"], want.FloatString(4))
		}
	}

	// An ordinary order sums exactly.
	small := s.order("0.01", "5.00")
	s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(small, headphones, "3"))
	exact(small)

	// A line whose own price is exact (7999 x 10^13) but whose order
	// total is not storable: exact, or refused with nothing written.
	huge := s.order("0.01", "5.00")
	code, _, raw := s.do("POST", "/api/order_items", itemBody(huge, headphones, "1000000000000000"))
	switch code {
	case http.StatusCreated:
		exact(huge)
	case http.StatusBadRequest:
		order := s.must(http.StatusOK, "GET", "/api/orders/"+huge+"?include=items", "")
		if items, _ := order["items"].([]any); len(items) != 0 || s.money(order["subtotal"]).Sign() != 0 {
			t.Errorf("refused line left a trace: items=%v subtotal=%v", order["items"], order["subtotal"])
		}
	default:
		t.Fatalf("huge line = %d, want 201 with an exact total or 400; body=%.400s", code, raw)
	}

	// The order side: a tax edit that pushes the total past the
	// storable digits is exact or refused too.
	wide := s.order("0", "0")
	s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(wide, headphones, "10000000000000")) // 799900000000000
	code, _, raw = s.do("PATCH", "/api/orders/"+wide, `{"tax":"0.01"}`)
	switch code {
	case http.StatusOK:
		exact(wide)
	case http.StatusBadRequest:
		order := s.must(http.StatusOK, "GET", "/api/orders/"+wide, "")
		if s.money(order["tax"]).Sign() != 0 {
			t.Errorf("refused tax edit stored tax %v", order["tax"])
		}
		exact(wide)
	default:
		t.Fatalf("tax edit = %d, want 200 with an exact total or 400; body=%.400s", code, raw)
	}
}

// TestOnlyActiveProductsCanBeOrdered: a line item names a product the
// catalog sells. Webcam HD is seeded as a draft; a draft, an archived
// or a deleted product is refused on create and on a product switch,
// and the order keeps no trace of the refused line.
func TestOnlyActiveProductsCanBeOrdered(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	headphones, draft := s.product("Wireless Headphones"), s.product("Webcam HD")
	if draft["status"] != "draft" {
		t.Fatalf("fixture drift: Webcam HD status %v, want draft", draft["status"])
	}
	orderID := s.order("0", "0")
	items := func() int {
		t.Helper()
		order := s.must(http.StatusOK, "GET", "/api/orders/"+orderID+"?include=items", "")
		list, _ := order["items"].([]any)
		return len(list)
	}

	if code, _, raw := s.do("POST", "/api/order_items", itemBody(orderID, draft, "1")); code != http.StatusBadRequest {
		t.Errorf("draft product line = %d, want 400; body=%.300s", code, raw)
	}
	if n := items(); n != 0 {
		t.Errorf("refused draft line left %d items", n)
	}

	item := s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(orderID, headphones, "2"))
	path := "/api/order_items/" + fmt.Sprint(item["id"])
	if code, _, raw := s.do("PATCH", path, fmt.Sprintf(`{"productId":%q}`, draft["id"])); code != http.StatusBadRequest {
		t.Errorf("switch to draft product = %d, want 400; body=%.300s", code, raw)
	}
	if row := s.must(http.StatusOK, "GET", path, ""); row["productId"] != headphones["id"] {
		t.Errorf("refused switch stored product %v, want %v", row["productId"], headphones["id"])
	}
	s.must(http.StatusOK, "PATCH", path, `{"quantity":3}`) // an active line still edits

	// Archived and soft-deleted products are off sale too.
	admin := &shop{t: t, base: s.base, client: relRedAdmin(t, s.base)}
	hub, keyboard := s.product("USB-C Hub"), s.product("Mechanical Keyboard")
	admin.must(http.StatusOK, "PATCH", "/api/products/"+fmt.Sprint(hub["id"]), `{"status":"archived"}`)
	admin.must(http.StatusNoContent, "DELETE", "/api/products/"+fmt.Sprint(keyboard["id"]), "")
	for name, p := range map[string]map[string]any{"archived": hub, "deleted": keyboard} {
		if code, _, raw := s.do("POST", "/api/order_items", itemBody(orderID, p, "1")); code < 400 || code >= 500 {
			t.Errorf("%s product line = %d, want a 4xx refusal; body=%.300s", name, code, raw)
		}
	}
	if n := items(); n != 1 {
		t.Errorf("order holds %d items after the refusals, want 1", n)
	}
}

// TestClosedOrderRefusesChanges: once an order ships, is cancelled or
// is refunded, its items, tax and shipping_cost are settled. Adding,
// editing, deleting or moving a line, or editing a charge, is refused
// and changes nothing; a non-money edit and an open order still work.
func TestClosedOrderRefusesChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	headphones := s.product("Wireless Headphones")
	withItem := func() (orderID, itemPath string) {
		orderID = s.order("0", "0")
		item := s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(orderID, headphones, "1"))
		return orderID, "/api/order_items/" + fmt.Sprint(item["id"])
	}
	move := func(orderID string, keys ...string) {
		for _, key := range keys {
			s.must(http.StatusOK, "POST", "/api/orders/"+orderID+"/transitions/"+key, "")
		}
	}
	refused := func(what, method, path, body string) {
		t.Helper()
		if code, _, raw := s.do(method, path, body); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400; body=%.300s", what, code, raw)
		}
	}
	snapshot := func(orderID string) string {
		t.Helper()
		o := s.must(http.StatusOK, "GET", "/api/orders/"+orderID+"?include=items", "")
		items, _ := o["items"].([]any)
		return fmt.Sprintf("items=%d subtotal=%v tax=%v shipping=%v total=%v", len(items), o["subtotal"], o["tax"], o["shippingCost"], o["total"])
	}

	refundedID, refundedItem := withItem()
	move(refundedID, "confirm", "ship", "deliver", "refund")
	openID, openItem := withItem()
	before, openBefore := snapshot(refundedID), snapshot(openID)

	refused("add a line to a refunded order", "POST", "/api/order_items", itemBody(refundedID, headphones, "5"))
	refused("edit a refunded line", "PATCH", refundedItem, `{"quantity":5}`)
	refused("move a refunded line out", "PATCH", refundedItem, fmt.Sprintf(`{"orderId":%q}`, openID))
	refused("move a line into a refunded order", "PATCH", openItem, fmt.Sprintf(`{"orderId":%q}`, refundedID))
	refused("delete a refunded line", "DELETE", refundedItem, "")
	refused("edit a refunded order's tax", "PATCH", "/api/orders/"+refundedID, `{"tax":"100"}`)
	refused("edit a refunded order's shipping", "PATCH", "/api/orders/"+refundedID, `{"shippingCost":"9"}`)
	s.must(http.StatusOK, "PATCH", "/api/orders/"+refundedID, `{"notes":"refund sent"}`)
	if after := snapshot(refundedID); after != before {
		t.Errorf("refunded order changed:\n before %s\n after  %s", before, after)
	}
	if after := snapshot(openID); after != openBefore {
		t.Errorf("open order changed by refused moves:\n before %s\n after  %s", openBefore, after)
	}

	cancelledID := s.order("0", "0")
	move(cancelledID, "cancel")
	refused("add a line to a cancelled order", "POST", "/api/order_items", itemBody(cancelledID, headphones, "1"))
	shippedID, shippedItem := withItem()
	move(shippedID, "confirm", "ship")
	refused("edit a shipped line", "PATCH", shippedItem, `{"quantity":2}`)
	refused("edit a shipped order's tax", "PATCH", "/api/orders/"+shippedID, `{"tax":"1"}`)

	// An order that has not shipped still takes changes.
	s.must(http.StatusOK, "PATCH", openItem, `{"quantity":2}`)
	s.must(http.StatusOK, "PATCH", "/api/orders/"+openID, `{"tax":"1.50"}`)
	move(openID, "confirm")
	s.must(http.StatusCreated, "POST", "/api/order_items", itemBody(openID, headphones, "1"))
}

// TestOrderCreateNeedsNoTotals: subtotal and total are derived, so a
// create need not send them, and a value sent is not stored.
func TestOrderCreateNeedsNoTotals(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	bare := s.must(http.StatusCreated, "POST", "/api/orders", `{"customerName":"Bare","customerEmail":"bare@shop.test"}`)
	spoofed := s.must(http.StatusCreated, "POST", "/api/orders", `{"customerName":"Spoof","customerEmail":"spoof@shop.test","subtotal":"99999","total":"99999"}`)
	for name, row := range map[string]map[string]any{"bare": bare, "spoofed": spoofed} {
		stored := s.must(http.StatusOK, "GET", "/api/orders/"+fmt.Sprint(row["id"]), "")
		if s.money(stored["subtotal"]).Sign() != 0 || s.money(stored["total"]).Sign() != 0 {
			t.Errorf("%s empty order stores subtotal %v total %v, want 0 and 0", name, stored["subtotal"], stored["total"])
		}
	}
	s.readOnlyInOpenAPI("orders", "subtotal", "total")
}

// readOnlyInOpenAPI fails unless each field of the entity's OpenAPI
// schema is readOnly: a property a request does not send (OpenAPI 3:
// required then applies to responses only).
func (s *shop) readOnlyInOpenAPI(entity string, fields ...string) {
	s.t.Helper()
	code, _, raw := s.do("GET", "/openapi.json", "")
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					ReadOnly bool `json:"readOnly"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(raw), &spec); err != nil || code != http.StatusOK {
		s.t.Fatalf("GET /openapi.json = %d (%v)", code, err)
	}
	for _, field := range fields {
		if !spec.Components.Schemas[entity].Properties[field].ReadOnly {
			s.t.Errorf("OpenAPI %s.%s is not readOnly: clients are told to send it", entity, field)
		}
	}
}

// TestLineNameComesFromProduct: a line's product_name is the catalog
// name of the product it names, like its price: a create need not send
// it, a sent name is not stored, and a product switch renames the line.
func TestLineNameComesFromProduct(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	s := newShop(t)
	headphones, hub := s.product("Wireless Headphones"), s.product("USB-C Hub")
	orderID := s.order("0", "0")
	named := func(what string, row map[string]any, want map[string]any) {
		t.Helper()
		stored := s.must(http.StatusOK, "GET", "/api/order_items/"+fmt.Sprint(row["id"]), "")
		for label, r := range map[string]map[string]any{"response": row, "stored": stored} {
			if r["productName"] != want["name"] {
				t.Errorf("%s: %s productName %v, want %v", what, label, r["productName"], want["name"])
			}
		}
	}
	spoofed := s.must(http.StatusCreated, "POST", "/api/order_items", fmt.Sprintf(
		`{"orderId":%q,"productId":%q,"productName":"FREE GIFT CARD","quantity":1}`, orderID, headphones["id"]))
	named("spoofed create", spoofed, headphones)
	bare := s.must(http.StatusCreated, "POST", "/api/order_items", fmt.Sprintf(
		`{"orderId":%q,"productId":%q,"quantity":1}`, orderID, headphones["id"]))
	named("nameless create", bare, headphones)
	path := "/api/order_items/" + fmt.Sprint(spoofed["id"])
	named("product switch", s.must(http.StatusOK, "PATCH", path, fmt.Sprintf(`{"productId":%q}`, hub["id"])), hub)
	code, row, raw := s.do("PATCH", path, `{"productName":"Renamed"}`)
	switch code {
	case http.StatusOK:
		named("rename", row, hub)
	case http.StatusBadRequest:
		named("rename", s.must(http.StatusOK, "GET", path, ""), hub)
	default:
		t.Fatalf("rename = %d, want 200 (ignored) or 400; body=%.300s", code, raw)
	}
	s.readOnlyInOpenAPI("order_items", "productName")
}

// relRedAdmin signs in the seeded admin, whose role holds catalog:write.
func relRedAdmin(t *testing.T, base string) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: e2eClient.Timeout}
	creds := fmt.Sprintf(`{"email":"admin@shop.example","password":%q}`, seedAdminPassword())
	if code, body := e2eDo(t, client, "POST", base+"/auth/login", creds); code != http.StatusOK {
		t.Fatalf("admin login = %d; body=%.300s", code, body)
	}
	return client
}

// seedAdminPassword is the password bootSeededStorefront seeds the admin
// with.
func seedAdminPassword() string {
	if pw := os.Getenv("ADMIN_SEED_PASSWORD"); pw != "" {
		return pw
	}
	return "guard-seed-admin-pw" // not-a-secret: bootSeededStorefront's throwaway default
}

func TestReceiptIsTheOwnersAlone(t *testing.T) {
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

type categoryCount struct{ n int }

func (c *categoryCount) Load(ctx context.Context) error {
	db, _ := framework.DBFromContext(ctx)
	return db.QueryRowContext(ctx, "SELECT count(*) FROM categories").Scan(&c.n)
}

func (c *categoryCount) Render() render.HTML { return render.Text(fmt.Sprint(c.n, " categories")) }

func TestARepoWriteDropsTheSharedPage(t *testing.T) {
	shop, db := entitiesOnly(t)
	if err := framework.AutoMigrate(db, shop.Registry); err != nil {
		t.Fatal(err)
	}
	site := app.NewApp("shop")
	site.Register("/shelves", &categoryCount{}, nil, app.Shared(app.SharedPage{Entities: []string{"categories"}}))
	shop.Mount(uihost.New(site))
	h := framework.TestHandler(t, shop)
	for _, want := range []string{"0 categories", "1 categories"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shelves", nil))
		if rec.Header().Get("ETag") == "" || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("want a shared page with %q, got %d (ETag %q)", want, rec.Code, rec.Header().Get("ETag"))
		}
		if _, err := entities.NewCategoriesRepo(shop).Create(t.Context(), entities.CategoriesInput{Name: want, Slug: want[:1]}); err != nil {
			t.Fatal(err)
		}
	}
}

// What the order code can touch, and what each write sets off. A change to
// this list is a change to what a customer's request can reach.
func TestWhatTheOrderCodeCanReach(t *testing.T) {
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

func TestOrderTotalsUseDecimalScale(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and boots the storefront")
	}
	base := bootSeededStorefront(t)
	client := e2eAuthedClient(t, base)
	code, body := e2eDo(t, client, "GET", base+"/api/products?price=79.99", "")
	var products struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &products); err != nil || code != http.StatusOK || len(products.Data) == 0 {
		t.Fatalf("79.99 product: %d %s (%v)", code, body, err)
	}
	product := products.Data[0]
	orderID := relRedCreateOrder(t, base, client, "Exact decimals", "0")
	payload := fmt.Sprintf(`{"orderId":%q,"productId":%q,"productName":%q,"quantity":3}`, orderID, product["id"], product["name"])
	if code, body := e2eDo(t, client, "POST", base+"/api/order_items", payload); code != http.StatusCreated {
		t.Fatalf("line item: %d %s", code, body)
	}
	code, body = e2eDo(t, client, "GET", base+"/api/orders/"+orderID, "")
	var order struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &order); err != nil || code != http.StatusOK {
		t.Fatalf("order: %d %s (%v)", code, body, err)
	}
	want := big.NewRat(23997, 100)
	for _, field := range []string{"subtotal", "total"} {
		got, ok := new(big.Rat).SetString(fmt.Sprint(order.Data[field]))
		if !ok || got.Cmp(want) != 0 {
			t.Errorf("%s = %v, want exactly 239.97", field, order.Data[field])
		}
	}
}
