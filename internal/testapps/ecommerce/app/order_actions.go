package main

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/experimental/needs"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"github.com/DonaldMurillo/gofastr/internal/testapps/ecommerce/app/orderactions"
)

var (
	receiptMail   = i18n.Define("shopfront.receipt.mail", "Email this receipt")
	receiptMailed = i18n.Define("shopfront.receipt.mailed", "The receipt is queued for your account's address")
	receiptAgain  = i18n.Define("shopfront.receipt.again", "Order again")
	receiptPlaced = i18n.Define("shopfront.receipt.placed", "Your new order is placed. This is its receipt.")
)

const mailsPerMinute = 5

func (s *OrderReceiptScreen) actions(ctx context.Context) render.HTML {
	if len(s.receipt.Items) == 0 {
		return ""
	}
	mail, again := "/orders/"+s.id+"/receipt/mail", "/orders/"+s.id+"/again"
	button := func(label i18n.Phrase, variant ui.ButtonVariant) render.HTML {
		return ui.Button(ui.ButtonConfig{Ctx: ctx, Label: label.Text(ctx), Variant: variant, Type: "submit"})
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
		ui.Form(ui.FormConfig{Ctx: ctx, Action: again, HideSubmit: true, SPA: true}, button(receiptAgain, ui.ButtonPrimary)),
		ui.Form(ui.FormConfig{Ctx: ctx, Action: mail, HideSubmit: true,
			ExtraAttrs: interactive.Post(mail).OnSuccessToast(receiptMailed.Text(ctx)).Attrs()}, button(receiptMail, ui.ButtonSecondary)),
	)
}

func placedNotice(ctx context.Context) render.HTML {
	if app.QueryFromContext(ctx).Get("placed") == "" {
		return ""
	}
	return ui.Callout(ui.CalloutConfig{Variant: ui.StatusSuccess}, render.Text(receiptPlaced.Text(ctx)))
}

func mountOrderActions(r *router.Router, n *needs.App) {
	orders := r.Group("/orders", auth.RequireSession(auth.WithRedirectOnFail("/login")))
	orders.Post("/{id}/again", orderAction(orderactions.OrderAgain(n), func(w http.ResponseWriter, r *http.Request, made string) {
		http.Redirect(w, r, "/orders/"+made+"/receipt?placed=1", http.StatusSeeOther)
	}))
	limit := middleware.RateLimit(middleware.RateLimitConfig{Capacity: mailsPerMinute})
	orders.Post("/{id}/receipt/mail", limit(orderAction(orderactions.MailReceipt(n), func(w http.ResponseWriter, _ *http.Request, _ string) {
		w.WriteHeader(http.StatusNoContent)
	})))
}

func orderAction(do func(context.Context, string) (string, error), done func(http.ResponseWriter, *http.Request, string)) http.Handler {
	return handler.RefuseCrossSite(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := do(r.Context(), router.Param(r, "id"))
		if err != nil {
			handler.WriteError(w, r, err)
			return
		}
		done(w, r, out)
	}))
}
