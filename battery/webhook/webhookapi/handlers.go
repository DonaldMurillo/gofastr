package webhookapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/router"
)

var (
	reasonSignIn           = handler.ReasonAuthenticationRequired
	reasonForbidden        = i18n.Define("webhookapi.forbidden", "you may not manage these webhooks")
	reasonNotFound         = i18n.Define("webhookapi.not_found", "webhook not found")
	reasonJSONOnly         = i18n.Define("webhookapi.json_only", "send the body as application/json")
	reasonBadEvents        = i18n.Define("webhookapi.bad_events", "events must name one or more catalog events, each once")
	reasonBadWebhook       = i18n.Define("webhookapi.bad_webhook", "the webhook was refused: {{detail}}")
	reasonBusy             = i18n.Define("webhookapi.busy", "the webhook changed while saving; try again")
	reasonNeedHTTPS        = i18n.Define("webhookapi.need_https", "the webhook URL must start with https://")
	reasonLimit            = i18n.Define("webhookapi.limit", "you have reached the limit of {{max}} webhooks")
	reasonTooSoon          = i18n.Define("webhookapi.too_soon", "a test was sent moments ago; try again shortly")
	reasonPaused           = i18n.Define("webhookapi.paused", "the webhook is paused; resume it to send a test")
	reasonNotDead          = i18n.Define("webhookapi.not_dead", "only a dead delivery can be replayed")
	reasonBadLimit         = i18n.Define("webhookapi.bad_limit", "limit must be a whole number from 1 to 100")
	reasonBadOverlap       = i18n.Define("webhookapi.bad_overlap", "overlapSeconds must be a whole number from 0 to {{max}}")
	reasonInternal         = i18n.StatusPhrase(http.StatusInternalServerError)
	maxBodyBytes     int64 = 64 << 10
)

// webhookView is a webhook as the routes show it: never its secret, which
// only the create (and rotate) answer carries.
type webhookView struct {
	ID      string    `json:"id"`
	URL     string    `json:"url"`
	Events  []string  `json:"events"`
	Paused  bool      `json:"paused"`
	Created time.Time `json:"created"`
	Secret  string    `json:"secret,omitempty"`
	// OldSecretUntil is when a rotated-out secret stops signing.
	OldSecretUntil *time.Time `json:"oldSecretUntil,omitempty"`
	// ConsecutiveFailures is the run of dead deliveries auto-pause counts.
	ConsecutiveFailures int `json:"consecutiveFailures"`
}

func viewOf(s webhook.Subscriber) webhookView {
	events := s.Events
	if events == nil {
		events = []string{}
	}
	v := webhookView{ID: s.ID, URL: s.URL, Events: events, Paused: !s.Active, Created: s.Created,
		ConsecutiveFailures: s.ConsecutiveFailures}
	if s.PreviousSecret != "" && time.Now().Before(s.PreviousSecretUntil) {
		until := s.PreviousSecretUntil
		v.OldSecretUntil = &until
	}
	return v
}

type deliveryView struct {
	ID             string          `json:"id"`
	Event          string          `json:"event"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	LastError      string          `json:"lastError,omitempty"`
	ResponseStatus int             `json:"responseStatus,omitempty"`
	ResponseBody   string          `json:"responseBody,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	NextAttemptAt  *time.Time      `json:"nextAttemptAt,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
}

func deliveryOf(d webhook.Delivery) deliveryView {
	v := deliveryView{
		ID: d.ID, Event: d.Event, Status: string(d.Status), Attempts: d.Attempts, LastError: d.LastError,
		ResponseStatus: d.ResponseStatus, ResponseBody: d.ResponseBody, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	if json.Valid(d.Payload) {
		v.Payload = d.Payload
	}
	if d.Status == webhook.StatusPending && !d.NextAttemptAt.IsZero() {
		at := d.NextAttemptAt
		v.NextAttemptAt = &at
	}
	return v
}

type handlers struct {
	api   *API
	scope scopeFunc
}

func (h handlers) events(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.scope(w, r, ActionRead); !ok {
		return
	}
	handler.Respond(w, r, map[string]any{"data": h.api.cfg.Events})
}

func (h handlers) list(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionRead)
	if !ok {
		return
	}
	subs, err := h.api.cfg.Manager.SubscribersIn(r.Context(), s)
	if err != nil {
		writeFail(w, r, http.StatusInternalServerError, reasonInternal)
		return
	}
	out := make([]webhookView, 0, len(subs))
	for _, sub := range subs {
		out = append(out, viewOf(sub))
	}
	handler.Respond(w, r, map[string]any{"data": out})
}

type createBody struct {
	URL    string   `json:"url"`
	Events []string `json:"events"`
	Paused bool     `json:"paused"`
}

func (h handlers) create(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionWrite)
	if !ok {
		return
	}
	var body createBody
	if !decode(w, r, &body) {
		return
	}
	events, ok := h.api.checkEvents(body.Events)
	if !ok {
		writeFail(w, r, http.StatusBadRequest, reasonBadEvents)
		return
	}
	if !h.api.checkURL(body.URL) {
		writeFail(w, r, http.StatusBadRequest, reasonNeedHTTPS)
		return
	}
	ctx := r.Context()
	mgr := h.api.cfg.Manager
	have, err := mgr.SubscribersIn(ctx, s)
	if err != nil {
		writeFail(w, r, http.StatusInternalServerError, reasonInternal)
		return
	}
	if max := h.api.limit(s); len(have) >= max {
		writeFail(w, r, http.StatusConflict, reasonLimit, map[string]any{"max": max})
		return
	}
	secret, err := newSecret()
	if err != nil {
		writeFail(w, r, http.StatusInternalServerError, reasonInternal)
		return
	}
	creator, _ := callerID(ctx)
	sub, err := mgr.SubscribeIn(ctx, s, webhook.Subscriber{URL: body.URL, Secret: secret, Events: events, Paused: body.Paused,
		CreatedBy: creator})
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	v := viewOf(sub)
	v.Secret = secret
	writeJSON(w, r, http.StatusCreated, map[string]any{"data": v})
}

func (h handlers) get(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionRead)
	if !ok {
		return
	}
	sub, err := h.api.cfg.Manager.SubscriberIn(r.Context(), s, router.Param(r, "id"))
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	handler.Respond(w, r, map[string]any{"data": viewOf(sub)})
}

type updateBody struct {
	URL    *string   `json:"url"`
	Events *[]string `json:"events"`
	Paused *bool     `json:"paused"`
}

func (h handlers) update(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionWrite)
	if !ok {
		return
	}
	var body updateBody
	if !decode(w, r, &body) {
		return
	}
	if body.URL != nil && !h.api.checkURL(*body.URL) {
		writeFail(w, r, http.StatusBadRequest, reasonNeedHTTPS)
		return
	}
	var events []string
	if body.Events != nil {
		if events, ok = h.api.checkEvents(*body.Events); !ok {
			writeFail(w, r, http.StatusBadRequest, reasonBadEvents)
			return
		}
	}
	ctx := r.Context()
	mgr := h.api.cfg.Manager
	sub, err := webhook.RetryOnConflict(func() (webhook.Subscriber, error) {
		sub, err := mgr.SubscriberIn(ctx, s, router.Param(r, "id"))
		if err != nil {
			return sub, err
		}
		if body.URL != nil {
			sub.URL = *body.URL
		}
		if body.Events != nil {
			sub.Events = events
		}
		if body.Paused != nil {
			sub.Paused = *body.Paused
			sub.Active = !*body.Paused
			if !*body.Paused {
				sub.ConsecutiveFailures = 0
			}
		}
		return mgr.SubscribeIn(ctx, s, sub)
	})
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	handler.Respond(w, r, map[string]any{"data": viewOf(sub)})
}

func (h handlers) remove(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionWrite)
	if !ok {
		return
	}
	if err := h.api.cfg.Manager.UnsubscribeIn(r.Context(), s, router.Param(r, "id")); err != nil {
		writeRefusal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rotateBody is the optional rotate body: how long, in seconds, the old
// secret keeps signing; default DefaultOverlap.
type rotateBody struct {
	OverlapSeconds *int64 `json:"overlapSeconds"`
}

func (h handlers) rotate(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionWrite)
	if !ok {
		return
	}
	var body rotateBody
	if r.ContentLength != 0 && !decode(w, r, &body) {
		return
	}
	overlap := DefaultOverlap
	if body.OverlapSeconds != nil {
		n := *body.OverlapSeconds
		if n < 0 || n > int64(MaxOverlap/time.Second) {
			writeFail(w, r, http.StatusBadRequest, reasonBadOverlap, map[string]any{"max": int64(MaxOverlap / time.Second)})
			return
		}
		overlap = time.Duration(n) * time.Second
	}
	secret, err := newSecret()
	if err != nil {
		writeFail(w, r, http.StatusInternalServerError, reasonInternal)
		return
	}
	sub, err := h.api.cfg.Manager.RotateSecretIn(r.Context(), s, router.Param(r, "id"), secret, overlap)
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	v := viewOf(sub)
	v.Secret = secret
	handler.Respond(w, r, map[string]any{"data": v})
}

func (h handlers) test(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionWrite)
	if !ok {
		return
	}
	d, err := h.api.cfg.Manager.TestIn(r.Context(), s, router.Param(r, "id"))
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusAccepted, map[string]any{"data": deliveryOf(d)})
}

func (h handlers) deliveries(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionRead)
	if !ok {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			writeFail(w, r, http.StatusBadRequest, reasonBadLimit)
			return
		}
		limit = n
	}
	ds, err := h.api.cfg.Manager.DeliveriesIn(r.Context(), s, router.Param(r, "id"), limit)
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	out := make([]deliveryView, 0, len(ds))
	for _, d := range ds {
		out = append(out, deliveryOf(d))
	}
	handler.Respond(w, r, map[string]any{"data": out})
}

func (h handlers) replay(w http.ResponseWriter, r *http.Request) {
	s, ok := h.scope(w, r, ActionWrite)
	if !ok {
		return
	}
	ctx := r.Context()
	mgr := h.api.cfg.Manager
	d, err := mgr.DeliveryIn(ctx, s, router.Param(r, "delivery"))
	if err == nil && d.SubscriberID != router.Param(r, "id") {
		err = webhook.ErrNotFound
	}
	if err != nil {
		writeRefusal(w, r, err)
		return
	}
	if d.Status != webhook.StatusDead {
		writeFail(w, r, http.StatusConflict, reasonNotDead)
		return
	}
	if err := mgr.ReplayIn(ctx, s, d.ID); err != nil {
		writeRefusal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// decode reads a JSON body of at most maxBodyBytes into dst, refusing an
// unknown field, so an owner or tenant in the body is an error, never used.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		writeFail(w, r, http.StatusUnsupportedMediaType, reasonJSONOnly)
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		writeFail(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
		return false
	}
	if err := handler.UnmarshalStrict(body, dst); err != nil {
		handler.WriteError(w, r, err)
		return false
	}
	return true
}

func writeRefusal(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, webhook.ErrNotFound):
		writeFail(w, r, http.StatusNotFound, reasonNotFound)
	case errors.Is(err, webhook.ErrTooSoon):
		w.Header().Set("Retry-After", strconv.Itoa(int(webhook.TestCooldown/time.Second)))
		writeFail(w, r, http.StatusTooManyRequests, reasonTooSoon)
	case errors.Is(err, webhook.ErrPaused):
		writeFail(w, r, http.StatusConflict, reasonPaused)
	case errors.Is(err, webhook.ErrConflict):
		writeFail(w, r, http.StatusConflict, reasonBusy)
	case errors.Is(err, webhook.ErrRefused):
		writeFail(w, r, http.StatusBadRequest, reasonBadWebhook, map[string]any{"detail": refusalDetail(err)})
	default:
		writeFail(w, r, http.StatusInternalServerError, reasonInternal)
	}
}

// refusalDetail is Subscribe's own message without the package prefix; it
// names what was wrong with the caller's input and holds no secret. An
// internal-address refusal gets a fixed text: its message names the
// address the host resolved to.
func refusalDetail(err error) string {
	if errors.Is(err, netguard.ErrInternalTarget) {
		return "the URL points to a private or internal address"
	}
	return strings.TrimPrefix(err.Error(), "webhook: ")
}

func writeFail(w http.ResponseWriter, r *http.Request, code int, reason i18n.Phrase, params ...map[string]any) {
	handler.WriteError(w, r, handler.Fail(code, reason, params...))
}

func writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		writeFail(w, r, http.StatusInternalServerError, reasonInternal)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_, _ = w.Write(append(body, '\n'))
}
