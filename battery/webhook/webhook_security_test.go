package webhook

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func assertURLsRejected(t *testing.T, urls []string, allowPrivate bool) {
	t.Helper()
	for _, u := range urls {
		if err := validateSubscriberURL(u, allowPrivate); err == nil {
			t.Errorf("SECURITY: [ssrf] validateSubscriberURL accepted %q (allowPrivate=%v)", u, allowPrivate)
		}
	}
}

func assertURLsAccepted(t *testing.T, urls []string, allowPrivate bool) {
	t.Helper()
	for _, u := range urls {
		if err := validateSubscriberURL(u, allowPrivate); err != nil {
			t.Errorf("validateSubscriberURL rejected %q (allowPrivate=%v): %v", u, allowPrivate, err)
		}
	}
}

func TestValidateSubscriberURL_RejectsLoopbackAndPrivate(t *testing.T) {
	assertURLsRejected(t, []string{
		"http://127.0.0.1/x", "http://localhost/x", "http://[::1]/x",
		"http://10.0.0.5/x", "http://192.168.1.1/x", "http://172.16.5.5/x",
		"http://169.254.169.254/latest/meta-data/iam/security-credentials/",
		"http://metadata.google.internal/computeMetadata/v1/instance/", "http://0.0.0.0/x",
	}, false)
}

func TestValidateSubscriberURL_RejectsNonHTTPSchemes(t *testing.T) {
	assertURLsRejected(t, []string{"file:///etc/passwd", "gopher://example.com/x", "ftp://example.com/x", "javascript:alert(1)", ""}, false)
}

func TestValidateSubscriberURL_AllowsPublicHTTPandHTTPS(t *testing.T) {
	assertURLsAccepted(t, []string{"https://api.example.com/hooks", "http://203.0.113.10/hook", "https://example.com:8443/x"}, false)
}

func TestValidateSubscriberURL_AllowPrivateLetsLoopbackThrough(t *testing.T) {
	assertURLsAccepted(t, []string{"http://127.0.0.1:9999/x"}, true)
	assertURLsRejected(t, []string{"file:///etc/passwd"}, true)
}

func TestSubscribe_RejectsSSRFURL(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{MaxAttempts: 1, Backoff: []time.Duration{0}, PollInterval: 5 * time.Millisecond})
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: "http://169.254.169.254/x", Secret: "shh"})
	if err == nil || (!strings.Contains(err.Error(), "169.254") && !strings.Contains(err.Error(), "metadata")) {
		t.Fatalf("expected SSRF rejection mentioning bad host, got %v", err)
	}
}

func TestSSRF_LocalhostRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://localhost:8080/admin", "http://localhost/secret", "http://127.0.0.1:9090/metrics", "http://[::1]:8080/debug"}, false)
}

func TestSSRF_PrivateIPsRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://10.0.0.1/admin", "http://172.16.0.1/internal", "http://192.168.1.1/router", "http://10.255.255.255/test"}, false)
}

func TestSSRF_CloudMetadataRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://169.254.169.254/latest/meta-data/", "http://169.254.169.254/computeMetadata/v1/", "http://metadata.google.internal/computeMetadata/v1/"}, false)
}

func TestSSRF_LinkLocalRejected(t *testing.T) {
	assertURLsRejected(t, []string{"http://169.254.1.1/internal"}, false)
}

func TestSSRF_UnsupportedSchemesRejected(t *testing.T) {
	assertURLsRejected(t, []string{"file:///etc/passwd", "gopher://internal:7070/_DELETE", "dict://internal:2628/get:secret", "ftp://internal/secret.txt", "ldap://internal/dc=example,dc=com"}, false)
}

func TestSSRF_EmptyURLRejected(t *testing.T)    { assertURLsRejected(t, []string{""}, false) }
func TestSSRF_MissingHostRejected(t *testing.T) { assertURLsRejected(t, []string{"http://"}, false) }
func TestSSRF_URLWithUserinfoRejected(t *testing.T) {
	t.Parallel()
	assertURLsRejected(t, []string{"https://alice:secret@example.com/hook"}, false)
}
func TestSSRFRefusesInternalSuffixHosts(t *testing.T) {
	assertURLsRejected(t, []string{"https://billing.internal/hook"}, false)
}
func TestSSRF_AllowPrivateOverrides(t *testing.T) {
	assertURLsAccepted(t, []string{"http://localhost:8080/test"}, true)
}
func TestSSRF_AllowPrivateStillEnforcesScheme(t *testing.T) {
	assertURLsRejected(t, []string{"file:///etc/passwd"}, true)
}

func TestSSRF_PublicURLAccepted(t *testing.T) {
	assertURLsAccepted(t, []string{"https://api.stripe.com/webhooks", "https://hooks.slack.com/services/xxx", "https://example.com/webhook"}, false)
}

func TestWebhookRejectsCGNATTarget(t *testing.T) {
	assertURLsRejected(t, []string{"http://100.64.0.1/hook", "http://100.127.255.254/hook", "http://[::ffff:10.0.0.5]/hook", "http://[::ffff:127.0.0.1]/hook"}, false)
	assertURLsAccepted(t, []string{"http://100.128.0.1/hook"}, false)
}

func TestSSRF_DialTimeRejectsInternalIP(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{})
	tr, ok := deliveryTransport(mgr)
	if !ok || tr == nil || tr.DialContext == nil {
		t.Fatalf("missing dial-time SSRF guard on %T", mgr.opts.HTTPClient.Transport)
	}
	srv := okServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := tr.DialContext(ctx, "tcp", strings.TrimPrefix(srv.URL, "http://"))
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil {
		t.Fatal("dial to loopback succeeded")
	}
}

func TestSSRF_DialTimeAllowsPublicIP(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{})
	tr, _ := deliveryTransport(mgr)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	if _, err := tr.DialContext(ctx, "tcp", "203.0.113.10:9"); err != nil && strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("guard rejected public address: %v", err)
	}
}

func TestSSRF_DialTimeHonorsAllowPrivate(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	tr, _ := deliveryTransport(mgr)
	srv := okServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := tr.DialContext(ctx, "tcp", strings.TrimPrefix(srv.URL, "http://"))
	mustOK(t, err)
	if conn != nil {
		_ = conn.Close()
	}
}

func dialLoopback(t *testing.T, c *http.Client) error {
	t.Helper()
	srv := okServer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := c.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	return err
}

func TestSSRF_CustomClientStillGuarded(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Timeout: 3 * time.Second}})
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("custom HTTPClient delivered to loopback")
	}
}

func TestSSRF_CustomTransportSettingsSurvive(t *testing.T) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 7
	var d net.Dialer
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return d.DialContext(ctx, network, addr)
	}
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: tr}})
	got, ok := mgr.opts.HTTPClient.Transport.(*netguard.ResolveGuard)
	if !ok || got.Inner != http.RoundTripper(tr) {
		t.Fatalf("expected ResolveGuard wrapping tr, got %T", mgr.opts.HTTPClient.Transport)
	}
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("custom *http.Transport delivered to loopback")
	}
}

func TestSSRF_AllowPrivateSkipsGuardOnCustomClient(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, HTTPClient: &http.Client{Timeout: 3 * time.Second}})
	mustOK(t, dialLoopback(t, mgr.opts.HTTPClient))
}

type flagRT struct{ called bool }

func (f *flagRT) RoundTrip(r *http.Request) (*http.Response, error) {
	f.called = true
	return http.DefaultTransport.RoundTrip(r)
}

func TestSSRF_CustomRoundTripperGuarded(t *testing.T) {
	rt := &flagRT{}
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: rt}})
	err := dialLoopback(t, mgr.opts.HTTPClient)
	if err == nil || !strings.Contains(err.Error(), "not allowed") || rt.called {
		t.Fatalf("custom RoundTripper guard failed: err=%v called=%v", err, rt.called)
	}
}

func TestSSRF_PlainTransportDialGuarded(t *testing.T) {
	inner := &http.Transport{MaxIdleConns: 7}
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: inner}})
	tr, ok := mgr.opts.HTTPClient.Transport.(*http.Transport)
	if !ok || tr == inner || inner.DialContext != nil || tr.MaxIdleConns != 7 {
		t.Fatalf("plain transport guard mismatch: %T MaxIdleConns=%d", mgr.opts.HTTPClient.Transport, tr.MaxIdleConns)
	}
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("plain transport delivered to loopback")
	}
}

func TestSSRF_DefaultCloneDialGuarded(t *testing.T) {
	inner := http.DefaultTransport.(*http.Transport).Clone()
	mgr := New(NewMemoryStore(), Options{HTTPClient: &http.Client{Transport: inner}})
	if _, ok := mgr.opts.HTTPClient.Transport.(*http.Transport); !ok {
		t.Fatalf("DefaultTransport clone wrapped as %T", mgr.opts.HTTPClient.Transport)
	}
	if err := dialLoopback(t, mgr.opts.HTTPClient); err == nil {
		t.Fatal("DefaultTransport clone delivered to loopback")
	}
}

func TestSubscriberURLLookupBounded(t *testing.T) {
	prev := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	t.Cleanup(func() { net.DefaultResolver = prev })
	start := time.Now()
	err := validateSubscriberURL("https://hangs.example.test/hook", false)
	if d := time.Since(start); d > 5*time.Second || err != nil {
		t.Fatalf("lookup took %s, err=%v", d, err)
	}
}

func TestVerify_RejectsDuplicateFields(t *testing.T) {
	secret, body, now := "top-secret", []byte(`{"event":"payment.succeeded"}`), time.Now().Unix()
	valid := SignWithTimestamp(secret, now, "", "", body)
	for name, hdr := range map[string]string{
		"duplicate-t": "t=1," + valid, "duplicate-v1": valid + ",v1=deadbeef",
		"repeat-after-extra-field": valid + ",kid=key-2,v1=deadbeef", "whitespace-t": valid + ", t=1",
		"whitespace-v1": valid + ",\tv1=deadbeef", "interleaved-repeat": strings.Replace(valid, ",v1=", ", t=1,kid=key-2,v1=", 1),
	} {
		if VerifyTimestamped(secret, hdr, "", "", body, time.Hour) {
			t.Errorf("%s: accepted ambiguous header %q", name, hdr)
		}
	}
	ts, mac, _ := strings.Cut(valid, ",")
	for name, hdr := range map[string]string{
		"trailing-field": valid + ",kid=key-2", "interleaved-field": ts + ",kid=key-2," + mac,
		"leading-field": "kid=key-2, " + valid, "reordered-fields": mac + "," + ts,
		"decorated-time": strings.Replace(valid, "t=", "t=+0", 1),
	} {
		if !VerifyTimestamped(secret, hdr, "", "", body, time.Hour) {
			t.Errorf("%s: rejected compatible header %q", name, hdr)
		}
	}
}

func TestSignature_ValidSignatureAccepted(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	if !VerifyTimestamped("test-secret", SignWithTimestamp("test-secret", time.Now().Unix(), "", "", body), "", "", body, 5*time.Minute) {
		t.Error("valid signature rejected")
	}
}

func TestSignature_WrongSecretRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	if VerifyTimestamped("wrong-secret", SignWithTimestamp("correct-secret", time.Now().Unix(), "", "", body), "", "", body, 5*time.Minute) {
		t.Error("wrong secret accepted")
	}
}

func TestSignature_ExpiredTimestampRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	oldSig := SignWithTimestamp("test-secret", time.Now().Add(-10*time.Minute).Unix(), "", "", body)
	if VerifyTimestamped("test-secret", oldSig, "", "", body, 5*time.Minute) {
		t.Error("expired timestamp accepted")
	}
	t.Run("one-minute-and-one-hour-windows", func(t *testing.T) {
		b := []byte(`{"k":1}`)
		h := SignWithTimestamp("topsecret", time.Now().Add(-10*time.Minute).Unix(), "", "", b)
		if !VerifyTimestamped("topsecret", h, "", "", b, time.Hour) || VerifyTimestamped("topsecret", h, "", "", b, time.Minute) {
			t.Error("tolerance window mismatch")
		}
	})
}

func TestSignature_TamperedBodyRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	sig := SignWithTimestamp("test-secret", time.Now().Unix(), "", "", body)
	if VerifyTimestamped("test-secret", sig, "", "", []byte(`{"event":"admin","role":"superuser"}`), 5*time.Minute) {
		t.Error("tampered body accepted")
	}
}

func TestSignature_InvalidHeaderFormatRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	for _, h := range []string{"", "invalid", "t1.not-a-number.sig", "12345"} {
		if VerifyTimestamped("test-secret", h, "", "", body, 5*time.Minute) {
			t.Errorf("malformed header %q accepted", h)
		}
	}
}

func TestSignature_FutureTimestampRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	if VerifyTimestamped("test-secret", SignWithTimestamp("test-secret", time.Now().Add(10*time.Minute).Unix(), "", "", body), "", "", body, 5*time.Minute) {
		t.Error("future timestamp accepted")
	}
}

func TestSignatureRejectsWrongMAC(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	for _, key := range []string{"first-key", "second-key"} {
		sig := SignWithTimestamp(key, time.Now().Unix(), "created", "delivery-1", body)
		if !VerifyTimestamped(key, sig, "created", "delivery-1", body, time.Minute) || VerifyTimestamped("wrong-key", sig, "created", "delivery-1", body, time.Minute) {
			t.Fatal("MAC check mismatch")
		}
	}
}

func TestVerifyRefusesANewlineInEventOrID(t *testing.T) {
	ts, body := time.Now().Unix(), []byte(`{}`)
	for _, c := range [][2]string{{"a\nb", "d1"}, {"a", "d\n1"}} {
		if VerifyTimestamped("s3cret", SignWithTimestamp("s3cret", ts, c[0], c[1], body), c[0], c[1], body, time.Minute) {
			t.Errorf("newline in %q/%q verified", c[0], c[1])
		}
	}
}

func TestVerifyRefusesARepeatedV1EvenWhenBothMatch(t *testing.T) {
	h := SignWithTimestamp("s3cret", time.Now().Unix(), "e", "d1", []byte(`{}`))
	_, sig, _ := strings.Cut(h, "v1=")
	if VerifyTimestamped("s3cret", h+",v1="+sig, "e", "d1", []byte(`{}`), time.Minute) {
		t.Error("repeated v1 verified")
	}
}

func TestSignatureBindsEventAndID(t *testing.T) {
	const secret = "whsec-test-0123456789" // not-a-secret: test fixture
	ts, body, tol := time.Now().Unix(), []byte(`{"id":1}`), DefaultTimestampTolerance
	sig := SignWithTimestamp(secret, ts, "order.created", "d1", body)
	if !VerifyTimestamped(secret, sig, "order.created", "d1", body, tol) {
		t.Fatal("genuine delivery did not verify")
	}
	if VerifyTimestamped(secret, sig, "order.deleted", "d1", body, tol) || VerifyTimestamped(secret, sig, "order.created", "d2", body, tol) {
		t.Error("relabelled event or id verified")
	}
	if VerifyTimestamped(secret, SignWithTimestamp(secret, ts, "a.b", "c", []byte("d")), "a", "b", []byte("c.d"), tol) ||
		VerifyTimestamped(secret, sig, "order.created\nd1", "", body, tol) {
		t.Error("separator or dot-shift verified")
	}
}

func TestTimestampedVerifierReadsHeaders(t *testing.T) {
	const secret = "whsec-test-0123456789" // not-a-secret: test fixture
	body := []byte(`{"id":1}`)
	req := httptest.NewRequest(http.MethodPost, "/hook", strings.NewReader(string(body)))
	req.Header.Set(EventHeader, "order.created")
	req.Header.Set(DeliveryIDHeader, "d1")
	req.Header.Set(SignatureHeader, SignWithTimestamp(secret, time.Now().Unix(), "order.created", "d1", body))
	verify := TimestampedVerifier(secret, time.Minute)
	mustOK(t, verify(req, body))
	req.Header.Set(EventHeader, "order.deleted")
	if err := verify(req, body); err == nil {
		t.Fatal("relabelled event verified")
	}
}

func TestVerifiersRefuseAmbiguousHeaders(t *testing.T) {
	const secret = "whsec-test-secret-0123456789" // not-a-secret: test fixture
	body, now := []byte(`{"event":"order.paid"}`), time.Now().Unix()
	t.Run("TimestampedVerifier", func(t *testing.T) { testTimestampedHeaderAmbiguity(t, secret, now, body) })
	t.Run("SignatureFormat", func(t *testing.T) { testFormatHeaderAmbiguity(t, secret, now, body) })
	t.Run("HMACSHA256Verifier", func(t *testing.T) { testHMACHdrAmbiguity(t, secret, body) })
}

func testTimestampedHeaderAmbiguity(t *testing.T, secret string, now int64, body []byte) {
	makeReq := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/in", nil)
		r.Header.Set(EventHeader, "order.paid")
		r.Header.Set(DeliveryIDHeader, "d1")
		r.Header.Set("X-GoFastr-Timestamp", strconv.FormatInt(now, 10))
		r.Header.Set(SignatureHeader, SignWithTimestamp(secret, now, "order.paid", "d1", body))
		return r
	}
	v := TimestampedVerifier(secret, time.Minute)
	mustOK(t, v(makeReq(), body))
	for name, mutate := range map[string]func(http.Header){
		"duplicate signature header":   func(h http.Header) { h.Add(SignatureHeader, "t=1,v1=deadbeef") },
		"duplicate event header":       func(h http.Header) { h.Add(EventHeader, "admin.grant") },
		"duplicate delivery id header": func(h http.Header) { h.Add(DeliveryIDHeader, "d2") },
		"mismatched timestamp header":  func(h http.Header) { h.Set("X-GoFastr-Timestamp", strconv.FormatInt(now-600, 10)) },
	} {
		r := makeReq()
		mutate(r.Header)
		if err := v(r, body); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func testFormatHeaderAmbiguity(t *testing.T, secret string, now int64, body []byte) {
	f := SignatureFormat{
		Header: "X-Acme-Signature", TimestampHeader: "X-Acme-Timestamp", NextHeader: "X-Acme-Signature-Next",
		Prefix: "sha256=", Signed: "{timestamp}\n{event}\n{delivery_id}\n{body}",
	}
	makeHeaders := func() http.Header {
		h := http.Header{}
		f.setHeaders(h, secret, now, "order.paid", "d1", body)
		return h
	}
	if !f.Verify(secret, makeHeaders(), body, time.Minute) {
		t.Fatal("happy path refused")
	}
	for name, mutate := range map[string]func(http.Header){
		"duplicate signature header": func(h http.Header) { h.Add(f.Header, "sha256=deadbeef") },
		"duplicate timestamp header": func(h http.Header) { h.Add(f.TimestampHeader, "9999999999") },
		"duplicate event header":     func(h http.Header) { h.Add(EventHeader, "admin.grant") },
		"newline in event header": func(h http.Header) {
			h.Set(EventHeader, "a\nb")
			h.Set(DeliveryIDHeader, "d1")
			h.Set(f.Header, f.Sign(secret, now, "a\nb", "d1", body))
		},
	} {
		h := makeHeaders()
		mutate(h)
		if f.Verify(secret, h, body, time.Minute) {
			t.Errorf("SignatureFormat.Verify accepted %s", name)
		}
	}
}

func testHMACHdrAmbiguity(t *testing.T, secret string, body []byte) {
	valid := ghSignature(body, secret)
	v := HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", secret)
	okReq := httptest.NewRequest(http.MethodPost, "/in", nil)
	okReq.Header.Set("X-Hub-Signature-256", valid)
	mustOK(t, v(okReq, body))
	dupReq := httptest.NewRequest(http.MethodPost, "/in", nil)
	dupReq.Header.Add("X-Hub-Signature-256", valid)
	dupReq.Header.Add("X-Hub-Signature-256", "sha256=deadbeef")
	if err := v(dupReq, body); err == nil {
		t.Error("HMACSHA256Verifier accepted duplicate header")
	}
}

func TestHMACVerifierEmptySecretRefuses(t *testing.T) {
	for _, secret := range blankSecrets {
		store := NewMemoryInboundStore()
		h, err := IngestHandler(IngestConfig{Source: "github", Verifier: HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", secret), Store: store})
		mustOK(t, err)
		body := []byte(`{"action":"forged-by-anyone"}`)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, newIngestRequest(http.MethodPost, string(body), map[string]string{"X-Hub-Signature-256": ghSignature(body, secret)}))
		envs, err := store.ListEnvelopes(context.Background(), "", 10)
		if rec.Code != http.StatusUnauthorized || err != nil || len(envs) != 0 {
			t.Fatalf("secret %q: code=%d envs=%d err=%v", secret, rec.Code, len(envs), err)
		}
	}
}

func TestVerifyTimestampedBlankSecretRefuses(t *testing.T) {
	body := []byte("x")
	for _, secret := range blankSecrets {
		if VerifyTimestamped(secret, SignWithTimestamp(secret, time.Now().Unix(), "", "", body), "", "", body, time.Hour) {
			t.Errorf("secret %q verified", secret)
		}
	}
}

func newRandomCodec(t *testing.T) SecretCodec {
	t.Helper()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	c, err := NewAESGCMSecretCodec(key)
	mustOK(t, err)
	return c
}

func TestNoopSecretCodec_PassesThrough(t *testing.T) {
	c := NoopSecretCodec{}
	if out, err := c.Encode("hunter2"); err != nil || out != "hunter2" {
		t.Fatalf("Encode = %q, %v", out, err)
	}
	if dec, err := c.Decode("hunter2"); err != nil || dec != "hunter2" {
		t.Fatalf("Decode = %q, %v", dec, err)
	}
}

func TestAESGCMSecretCodec_RoundTrip(t *testing.T) {
	c := newRandomCodec(t)
	enc, err := c.Encode("topsecret-subscriber-key")
	mustOK(t, err)
	if enc == "topsecret-subscriber-key" || !strings.HasPrefix(enc, "wbenc:v1:") {
		t.Fatalf("unexpected encoded form %q", enc)
	}
	if dec, err := c.Decode(enc); err != nil || dec != "topsecret-subscriber-key" {
		t.Fatalf("decode = %q, %v", dec, err)
	}
}

func TestAESGCMSecretCodec_DecodeRejectsTamper(t *testing.T) {
	c := newRandomCodec(t)
	enc, _ := c.Encode("hello")
	bad := []byte(enc)
	bad[len(bad)-5] ^= 0x01
	if _, err := c.Decode(string(bad)); err == nil {
		t.Fatal("tampered ciphertext decoded")
	}
}

func TestAESGCMSecretCodec_DecodeAcceptsLegacyPlaintext(t *testing.T) {
	if got, err := newRandomCodec(t).Decode("legacy-plaintext-secret"); err != nil || got != "legacy-plaintext-secret" {
		t.Fatalf("legacy plaintext = %q, %v", got, err)
	}
}

func TestAESGCMSecretCodec_RejectsShortKey(t *testing.T) {
	if _, err := NewAESGCMSecretCodec([]byte("too-short")); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestSQLStore_WithSecretCodecEncryptsAtRest(t *testing.T) {
	db, _ := openSQLStore(t)
	store, err := NewSQLStore(db, WithSQLSecretCodec(newRandomCodec(t)))
	mustOK(t, err)
	ctx := context.Background()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "abc", URL: "https://x.example.com/h", Secret: "shared-with-customer", Events: []string{"*"}, Active: true}))
	var rawSecret string
	mustOK(t, db.QueryRow("SELECT secret FROM webhook_subscribers WHERE id = ?", "abc").Scan(&rawSecret))
	if rawSecret == "shared-with-customer" || !strings.HasPrefix(rawSecret, "wbenc:") {
		t.Fatalf("unexpected stored secret %q", rawSecret)
	}
	if got, err := store.GetSubscriber(ctx, "abc"); err != nil || got == nil || got.Secret != "shared-with-customer" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if all, err := store.ListSubscribers(ctx); err != nil || len(all) != 1 || all[0].Secret != "shared-with-customer" {
		t.Fatalf("list = %+v, %v", all, err)
	}
}

func TestSecretAESGCMSecretCodec_RoundTrip(t *testing.T) {
	c := testCodec(t)
	enc, err := c.Encode("super-secret-webhook-key")
	mustOK(t, err)
	if enc == "super-secret-webhook-key" {
		t.Error("encoded equals plaintext")
	}
	if dec, err := c.Decode(enc); err != nil || dec != "super-secret-webhook-key" {
		t.Errorf("decoded = %q, %v", dec, err)
	}
}

func TestSecretAESGCMSecretCodec_DifferentCiphertexts(t *testing.T) {
	c := testCodec(t)
	e1, _ := c.Encode("same-secret")
	e2, _ := c.Encode("same-secret")
	if e1 == e2 {
		t.Error("identical ciphertexts for same plaintext")
	}
}

func TestSecretAESGCMSecretCodec_WrongKeyRejected(t *testing.T) {
	k1, k2 := make([]byte, 32), make([]byte, 32)
	k2[0] = 1
	c1, _ := NewAESGCMSecretCodec(k1)
	c2, _ := NewAESGCMSecretCodec(k2)
	enc, _ := c1.Encode("secret")
	if _, err := c2.Decode(enc); err == nil {
		t.Error("wrong key decoded")
	}
}

func TestSecretAESGCMSecretCodec_InvalidKeyLength(t *testing.T) {
	if _, err := NewAESGCMSecretCodec([]byte("short")); err == nil {
		t.Error("short key accepted")
	}
}

func TestSecretNoopCodec_NoEncryption(t *testing.T) {
	if encoded, _ := (NoopSecretCodec{}).Encode("secret"); encoded != "secret" {
		t.Error("NoopSecretCodec modified plaintext")
	}
}

func TestSecretAESGCMSecretCodec_TamperedCiphertextRejected(t *testing.T) {
	c := testCodec(t)
	enc, _ := c.Encode("secret")
	if _, err := c.Decode(enc[:len(enc)-4] + "XXXX"); err == nil {
		t.Error("tampered ciphertext accepted")
	}
}

func TestDeliverySendsSubscriberAuth(t *testing.T) {
	for _, tc := range []struct {
		name, header, want string
		auth               Auth
	}{
		{"bearer", "Authorization", "Bearer tok-1", Auth{Kind: AuthBearer, Token: "tok-1"}},
		{"api key default header", "X-API-Key", "key-1", Auth{Kind: AuthAPIKey, Token: "key-1"}},
		{"api key custom header", "X-Receiver-Key", "key-2", Auth{Kind: AuthAPIKey, Token: "key-2", Header: "X-Receiver-Key"}},
		{"basic", "Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte("svc:pw")), Auth{Kind: AuthBasic, Username: "svc", Password: "pw"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c headerCatcher
			srv := httptest.NewServer(c.handler(http.StatusNoContent, ""))
			defer srv.Close()
			d := deliverOnce(t, Subscriber{URL: srv.URL, Auth: tc.auth}, Options{})
			h := c.last(t)
			if h.Get(tc.header) != tc.want || h.Get(SignatureHeader) == "" || d.Status != StatusSuccess || d.ResponseStatus != http.StatusNoContent {
				t.Fatalf("hdr=%q sig=%q delivery=%s/%d", h.Get(tc.header), h.Get(SignatureHeader), d.Status, d.ResponseStatus)
			}
		})
	}
}

func newRedirectPair(t *testing.T) (redirector, target *httptest.Server, elsewhere *headerCatcher) {
	t.Helper()
	elsewhere = &headerCatcher{}
	target = httptest.NewServer(elsewhere.handler(http.StatusOK, ""))
	t.Cleanup(target.Close)
	redirector = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	return redirector, target, elsewhere
}

func TestDeliveryWithAuthRefusesRedirect(t *testing.T) {
	redirector, _, elsewhere := newRedirectPair(t)
	d := deliverOnce(t, Subscriber{URL: redirector.URL, Auth: Auth{Kind: AuthAPIKey, Token: "key-1"}}, Options{HTTPClient: &http.Client{Timeout: 5 * time.Second}})
	if elsewhere.count() != 0 || d.Status == StatusSuccess || d.ResponseStatus != http.StatusTemporaryRedirect {
		t.Fatalf("redirect leaked: hits=%d status=%s/%d", elsewhere.count(), d.Status, d.ResponseStatus)
	}
}

func TestDefaultClientRefusesRedirect(t *testing.T) {
	redirector, _, elsewhere := newRedirectPair(t)
	d := deliverOnce(t, Subscriber{URL: redirector.URL}, Options{})
	if elsewhere.count() != 0 || d.ResponseStatus != http.StatusTemporaryRedirect {
		t.Fatalf("redirect target hits=%d status=%d", elsewhere.count(), d.ResponseStatus)
	}
}

func TestDeliveryRecordsResponse(t *testing.T) {
	var c headerCatcher
	srv := httptest.NewServer(c.handler(http.StatusUnauthorized, "invalid api key\x1b[31m"+strings.Repeat("x", 4000)))
	defer srv.Close()
	d := deliverOnce(t, Subscriber{URL: srv.URL}, Options{ResponseBodyLimit: 64})
	if d.ResponseStatus != http.StatusUnauthorized || d.LastError != "http 401" || !strings.HasPrefix(d.ResponseBody, "invalid api key") || strings.ContainsRune(d.ResponseBody, 0x1b) || len(d.ResponseBody) > 72 {
		t.Fatalf("unexpected response record: %+v", d)
	}
	if d = deliverOnce(t, Subscriber{URL: srv.URL}, Options{ResponseBodyLimit: -1}); d.ResponseBody != "" || d.ResponseStatus != http.StatusUnauthorized {
		t.Fatalf("limit -1 kept %q/%d", d.ResponseBody, d.ResponseStatus)
	}
}

func TestSubscribeRefusesMalformedAuth(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true, AllowPlaintextAuth: true})
	bad := map[string]Auth{
		"unknown kind": {Kind: "digest", Token: "x"}, "credential, no kind": {Token: "x"},
		"bearer no token": {Kind: AuthBearer}, "bearer with header": {Kind: AuthBearer, Token: "x", Header: "X-Key"},
		"bearer with username": {Kind: AuthBearer, Token: "x", Username: "u"}, "bearer with password": {Kind: AuthBearer, Token: "x", Password: "p"},
		"bearer with basic": {Kind: AuthBearer, Token: "x", Username: "u", Password: "p"}, "api key with username": {Kind: AuthAPIKey, Token: "x", Username: "u"},
		"api key with password": {Kind: AuthAPIKey, Token: "x", Password: "p"}, "api key with basic": {Kind: AuthAPIKey, Token: "x", Username: "u", Password: "p"},
		"api key no token": {Kind: AuthAPIKey}, "crlf in token": {Kind: AuthBearer, Token: "x\r\nX-Evil: 1"}, // not-a-secret: test fixture credential
		"bad header name": {Kind: AuthAPIKey, Token: "x", Header: "X Key"}, "host header": {Kind: AuthAPIKey, Token: "x", Header: "Host"},
		"content-type": {Kind: AuthAPIKey, Token: "x", Header: "content-type"}, "gofastr header": {Kind: AuthAPIKey, Token: "x", Header: "X-GoFastr-Event"},
		"signature header": {Kind: AuthAPIKey, Token: "x", Header: SignatureHeader}, "basic no user": {Kind: AuthBasic, Password: "p"},
		"basic colon user": {Kind: AuthBasic, Username: "a:b", Password: "p"}, "basic with token": {Kind: AuthBasic, Username: "a", Password: "p", Token: "x"},
		"basic with header": {Kind: AuthBasic, Username: "a", Password: "p", Header: "X-Key"}, "no kind, header": {Header: "X-Key"},
		"no kind, username": {Username: "a"}, "no kind, password": {Password: "p"},
		"crlf in username": {Kind: AuthBasic, Username: "a\r\nX-Evil", Password: "p"}, "crlf in password": {Kind: AuthBasic, Username: "a", Password: "p\r\nX-Evil: 1"}, // not-a-secret: test fixture credential
	}
	for name, a := range bad {
		_, err := mgr.Subscribe(context.Background(), Subscriber{URL: "http://127.0.0.1:1/", Secret: "s", Auth: a})
		if err == nil || (a.Token != "" && strings.Contains(err.Error(), a.Token)) {
			t.Errorf("%s: bad error %v", name, err)
		}
	}
}

func TestSQLStoreSealsAuth(t *testing.T) {
	db := sqltest.OpenMemory(t)
	s, err := NewSQLStore(db, WithSQLSecretCodec(testCodec(t)))
	mustOK(t, err)
	ctx := context.Background()
	want := Auth{Kind: AuthAPIKey, Token: "very-secret-key", Header: "X-Receiver-Key"} // not-a-secret: test fixture credential
	mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: "s1", URL: "https://example.com/h", Secret: "shh", Events: []string{"*"}, Active: true, Created: time.Now(), Auth: want}))
	var raw string
	mustOK(t, db.QueryRow("SELECT auth FROM webhook_subscribers WHERE id = 's1'").Scan(&raw))
	if raw == "" || strings.Contains(raw, "very-secret-key") || strings.Contains(raw, "X-Receiver-Key") {
		t.Fatalf("auth not sealed: %q", raw)
	}
	if got, err := s.GetSubscriber(ctx, "s1"); err != nil || got == nil || got.Auth != want {
		t.Fatalf("get auth = %+v, %v", got, err)
	}
	if all, err := s.ListSubscribers(ctx); err != nil || len(all) != 1 || all[0].Auth != want {
		t.Fatalf("list auth = %+v, %v", all, err)
	}
	mustOK(t, s.AddSubscriber(ctx, Subscriber{ID: "s2", URL: "https://example.com/h", Secret: "shh", Events: []string{"*"}, Active: true, Created: time.Now()}))
	if got, err := s.GetSubscriber(ctx, "s2"); err != nil || got.Auth != (Auth{}) {
		t.Fatalf("no-auth read back %+v, %v", got, err)
	}
}

func TestSQLStoreUpgradesOldTables(t *testing.T) {
	db := sqltest.OpenMemory(t)
	execAll(t, db, []string{
		`CREATE TABLE webhook_subscribers (id TEXT PRIMARY KEY, url TEXT NOT NULL, secret TEXT NOT NULL, events TEXT NOT NULL, active INTEGER NOT NULL, created DATETIME NOT NULL)`,
		`CREATE TABLE webhook_deliveries (id TEXT PRIMARY KEY, subscriber_id TEXT NOT NULL, event TEXT NOT NULL, payload BLOB NOT NULL, attempts INTEGER NOT NULL, status TEXT NOT NULL, last_error TEXT NOT NULL, next_attempt_at DATETIME, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`,
		`INSERT INTO webhook_subscribers VALUES ('old', 'https://example.com', 'shh', '["*"]', 1, '2026-01-01 00:00:00')`,
	})
	s := openPlaintext(t, db)
	ctx := context.Background()
	if got, err := s.GetSubscriber(ctx, "old"); err != nil || got == nil || got.Auth != (Auth{}) {
		t.Fatalf("old subscriber = %+v, %v", got, err)
	}
	mustOK(t, s.AddDelivery(ctx, Delivery{ID: "d1", SubscriberID: "old", Event: "e", Payload: []byte("{}"), Status: StatusFailed, ResponseStatus: 503, ResponseBody: "busy", CreatedAt: time.Now(), UpdatedAt: time.Now()}))
	if ds, err := s.ListDeliveries(ctx, "old", 0); err != nil || len(ds) != 1 || ds[0].ResponseStatus != 503 || ds[0].ResponseBody != "busy" {
		t.Fatalf("delivery = %+v, %v", ds, err)
	}
}

func TestCredentialClientWithoutNew(t *testing.T) {
	for _, m := range []*Manager{{}, {opts: Options{HTTPClient: &http.Client{}}}} {
		if c := m.credentialClient(); c == nil || c.CheckRedirect == nil {
			t.Fatalf("credentialClient = %+v", c)
		}
	}
}

func TestPlaintextAuthRefused(t *testing.T) {
	ctx := context.Background()
	strict := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := strict.Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1/h", Secret: "s", Auth: Auth{Kind: AuthBearer, Token: "tok-secret"}}); err == nil || strings.Contains(err.Error(), "tok-secret") { // not-a-secret: test fixture credential
		t.Fatalf("Subscribe(http+Auth) = %v", err)
	}
	_, err := strict.Subscribe(ctx, Subscriber{URL: "https://93.184.216.34/h", Secret: "s", Auth: Auth{Kind: AuthBearer, Token: "x"}})
	mustOK(t, err)
	_, err = strict.Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1/h", Secret: "s"})
	mustOK(t, err)
	_, err = New(NewMemoryStore(), Options{AllowPrivateNetworks: true, AllowPlaintextAuth: true}).Subscribe(ctx, Subscriber{URL: "http://127.0.0.1:1/h", Secret: "s", Auth: Auth{Kind: AuthBearer, Token: "x"}})
	mustOK(t, err)

	var c headerCatcher
	srv := httptest.NewServer(c.handler(http.StatusOK, ""))
	defer srv.Close()
	store := NewMemoryStore()
	mustOK(t, store.AddSubscriber(ctx, Subscriber{ID: "direct", URL: srv.URL, Secret: "s", Events: []string{"*"}, Active: true, Created: time.Now(), Auth: Auth{Kind: AuthAPIKey, Token: "key-secret"}})) // not-a-secret: test fixture credential
	mgr := New(store, Options{AllowPrivateNetworks: true, MaxAttempts: 3, Backoff: []time.Duration{time.Hour}})
	_, err = mgr.Publish(ctx, "orders.created", []byte("{}"))
	mustOK(t, err)
	mgr.tick(ctx)
	ds, _ := store.ListDeliveries(ctx, "direct", 0)
	if c.count() != 0 || len(ds) != 1 || ds[0].Status == StatusSuccess || ds[0].LastError != errPlaintextAuth.Error() {
		t.Fatalf("direct plain auth hits=%d ds=%+v", c.count(), ds)
	}
}

func TestDeliveryRedactsEchoedCredential(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("bad key " + r.Header.Get("X-API-Key") + " / " + r.Header.Get("Authorization")))
	}))
	defer echo.Close()
	basic := base64.StdEncoding.EncodeToString([]byte("svc:pw-very-secret"))
	for name, a := range map[string]Auth{
		"api key": {Kind: AuthAPIKey, Token: "key-very-secret"},                   // not-a-secret: test fixture credential
		"bearer":  {Kind: AuthBearer, Token: "tok-very-secret"},                   // not-a-secret: test fixture credential
		"basic":   {Kind: AuthBasic, Username: "svc", Password: "pw-very-secret"}, // not-a-secret: test fixture credential
	} {
		d := deliverOnce(t, Subscriber{URL: echo.URL, Auth: a}, Options{})
		if strings.Contains(d.ResponseBody, "very-secret") || strings.Contains(d.ResponseBody, basic) || !strings.Contains(d.ResponseBody, redactedCredential) {
			t.Errorf("%s: ResponseBody = %q", name, d.ResponseBody)
		}
	}
}

func TestCustomClientRefusesRedirects(t *testing.T) {
	redirector, _, target := newRedirectPair(t)
	allowAny := func(*http.Request, []*http.Request) error { return nil }
	for _, tc := range []struct {
		name   string
		client *http.Client
		scoped bool
	}{
		{"global custom timeout", &http.Client{Timeout: 5 * time.Second}, false},
		{"scoped custom timeout", &http.Client{Timeout: 5 * time.Second}, true},
		{"scoped permissive CheckRedirect", &http.Client{Timeout: 5 * time.Second, CheckRedirect: allowAny}, true},
	} {
		t.Run(tc.name, func(t *testing.T) { runRedirectRefusalCase(t, redirector.URL, target, tc.client, tc.scoped) })
	}
	okSrv := okServer(t, nil)
	if d := deliverOnce(t, Subscriber{URL: okSrv.URL}, Options{HTTPClient: &http.Client{Timeout: 5 * time.Second}}); d.Status != StatusSuccess || d.ResponseStatus != http.StatusOK {
		t.Errorf("happy path = %s/%d", d.Status, d.ResponseStatus)
	}
}

func runRedirectRefusalCase(t *testing.T, url string, target *headerCatcher, client *http.Client, scoped bool) {
	t.Helper()
	target.mu.Lock()
	target.seen = nil
	target.mu.Unlock()
	store := NewMemoryStore()
	mgr := New(store, Options{AllowPrivateNetworks: true, MaxAttempts: 2, Backoff: []time.Duration{time.Hour}, HTTPClient: client, Scoped: scoped})
	ctx := context.Background()
	var subID string
	if scoped {
		cp := *mgr.scopedClient
		cp.Transport = mgr.opts.HTTPClient.Transport
		mgr.scopedClient = &cp
		subID = storeScoped(t, mgr, Scope{Owner: "alice", Tenant: "t1"}, Subscriber{URL: url, Secret: "shh"}).ID
		if n, err := mgr.PublishScoped(ctx, Scope{Owner: "alice", Tenant: "t1"}, "orders.created", []byte(`{"id":1}`)); err != nil || n != 1 {
			t.Fatalf("PublishScoped = %d, %v", n, err)
		}
	} else {
		sub, err := mgr.Subscribe(ctx, Subscriber{URL: url, Secret: "shh"})
		mustOK(t, err)
		subID = sub.ID
		if n, err := mgr.Publish(ctx, "orders.created", []byte(`{"id":1}`)); err != nil || n != 1 {
			t.Fatalf("Publish = %d, %v", n, err)
		}
	}
	mgr.tick(ctx)
	ds, err := store.ListDeliveries(ctx, subID, 0)
	if target.count() != 0 || err != nil || len(ds) != 1 || ds[0].Status == StatusSuccess || ds[0].ResponseStatus != http.StatusTemporaryRedirect {
		t.Errorf("hits=%d ds=%+v err=%v", target.count(), ds, err)
	}
}

type errRoundTripper struct{ err error }

func (e errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, e.err }

func TestTransportErrorScrubsControlBytes(t *testing.T) {
	srv, pool := tlsServerWithCraftedSAN(t, "evil\x1b[31m\r\n\x00.example")
	defer srv.Close()
	tlsClient := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "other.example"}}}
	d := deliverOnce(t, Subscriber{URL: srv.URL}, Options{HTTPClient: tlsClient})
	if d.LastError == "" || strings.ContainsAny(d.LastError, "\x1b\r\n\x00") {
		t.Errorf("bad TLS LastError: %q", d.LastError)
	}
	const token = "tok-super-secret-value" // not-a-secret: test fixture credential
	d2 := deliverOnce(t, Subscriber{URL: srv.URL, Auth: Auth{Kind: AuthBearer, Token: token}},
		Options{HTTPClient: &http.Client{Timeout: 5 * time.Second, Transport: errRoundTripper{errors.New("upstream refused " + token + "\x1b[31m")}}})
	if strings.Contains(d2.LastError, token) || strings.ContainsAny(d2.LastError, "\x1b\x00") {
		t.Errorf("LastError leaked token/control: %q", d2.LastError)
	}
}

func tlsServerWithCraftedSAN(t *testing.T, dnsName string) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mustOK(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "evil"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	mustOK(t, err)
	cert, err := x509.ParseCertificate(der)
	mustOK(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	return srv, pool
}

func TestDeliveryStoresOnlyTransportErrorCategory(t *testing.T) {
	sub := Subscriber{URL: "https://receiver.example/private-path?token=private-value"}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "webhook request timed out"},
		{fmt.Errorf("resolve: %w", &net.DNSError{IsTimeout: true}), "webhook request timed out"},
		{errors.Join(errors.New("transport"), context.DeadlineExceeded), "webhook request timed out"},
		{errors.New("private transport detail"), "webhook transport error"},
	} {
		d := deliverOnce(t, sub, Options{HTTPClient: &http.Client{Transport: errRoundTripper{tc.err}}})
		if d.Status != StatusPending || d.Attempts != 1 || d.NextAttemptAt.IsZero() || d.LastError != tc.want {
			t.Errorf("got %s/%d/%q, want retry %q", d.Status, d.Attempts, d.LastError, tc.want)
		}
	}
}

func assertPublishRefused(t *testing.T, event string, payload []byte) {
	t.Helper()
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	_, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"*"}})
	mustOK(t, err)
	if queued, err := mgr.Publish(context.Background(), event, payload); err == nil || queued != 0 {
		t.Fatalf("Publish accepted %q: queued=%d err=%v", event, queued, err)
	}
}

func TestPublish_RejectsCRLFEventName(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created\r\nX-Evil: 1", []byte("{}"))
}
func TestPublish_RejectsNULEventName(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created\x00admin", []byte("{}"))
}

func TestSubscribe_RejectsCRLFEventPattern(t *testing.T) {
	t.Parallel()
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"orders.*\r\nadmin.*"}}); err == nil {
		t.Fatal("Subscribe accepted CRLF pattern")
	}
}

func TestSubscribe_RejectsNULEventPattern(t *testing.T) {
	t.Parallel()
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"orders.*\x00admin.*"}}); err == nil {
		t.Fatal("Subscribe accepted NUL pattern")
	}
}

func TestEventNameRejectsC1Controls(t *testing.T) {
	for _, name := range []string{"orders.paid\u009b[2J", "orders.paid\u0085", "orders.paid\u009c"} {
		if err := validateEventName(name); err == nil {
			t.Errorf("validateEventName accepted C1 %q", name)
		}
	}
	assertPublishRefused(t, "orders.paid\u009b[2J", []byte(`{}`))
	mgr := New(NewMemoryStore(), Options{AllowPrivateNetworks: true})
	if _, err := mgr.Subscribe(context.Background(), Subscriber{URL: "https://example.com/hook", Secret: "x", Events: []string{"orders.\u009b"}}); err == nil {
		t.Error("Subscribe accepted C1 pattern")
	}
}

func TestPublish_RejectsInvalidJSONPayload(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created", []byte("{not-json"))
}

func TestPublish_RejectsOversizedPayload(t *testing.T) {
	t.Parallel()
	assertPublishRefused(t, "orders.created", []byte(`{"blob":"`+strings.Repeat("a", 10*1024*1024)+`"}`))
}

type panicDiagnosticStore struct{ Store }

func (panicDiagnosticStore) DueDeliveries(context.Context, time.Time, int) ([]Delivery, error) {
	panic("store\nforged\x1b\u202e")
}
func (panicDiagnosticStore) GetSubscriber(context.Context, string) (*Subscriber, error) {
	panic("store\nforged\x1b\u202e")
}
func (panicDiagnosticStore) UpdateDelivery(context.Context, Delivery) error {
	panic("store\nforged\x1b\u202e")
}
func (panicDiagnosticStore) releaseClaim(context.Context, Delivery, time.Time) error {
	panic("store\nforged\x1b\u202e")
}

func TestStorePanicLogsAreScrubbed(t *testing.T) {
	for _, op := range []string{"tick", "release", "attempt", "save"} {
		t.Run(op, func(t *testing.T) {
			var diagnostic string
			store := panicDiagnosticStore{}
			m := New(store, Options{Logger: func(f string, a ...any) { diagnostic = fmt.Sprintf(f, a...) }})
			d := Delivery{ID: "delivery-1", Status: StatusPending}
			switch op {
			case "tick":
				m.tick(t.Context())
			case "release":
				m.releaseClaims(t.Context(), store, []Delivery{d})
			case "attempt":
				m.attempt(t.Context(), d)
			case "save":
				m.saveDelivery(d)
			}
			if !strings.Contains(diagnostic, "store") || (!strings.Contains(diagnostic, "pending") && !strings.Contains(diagnostic, "lease")) || strings.ContainsAny(diagnostic, "\n\x1b\u202e") {
				t.Fatalf("unsafe recovery diagnostic: %q", diagnostic)
			}
		})
	}
}

func TestSubscriberRefusesUnstorableText(t *testing.T) {
	_, store := openSQLStore(t)
	mgr := New(store, Options{AllowPrivateNetworks: true})
	ctx := context.Background()
	for _, invalid := range []string{"bad\x00text", "bad\xfftext", "bad\xe2\x82"} {
		for _, sub := range []Subscriber{
			{ID: "safe", URL: "https://8.8.8.8/hook" + invalid, Secret: "test-signing-key"},
			{ID: "safe", URL: "https://8.8.8.8/hook", Secret: invalid},
			{ID: invalid, URL: "https://8.8.8.8/hook", Secret: "test-signing-key"},
		} {
			if _, err := mgr.Subscribe(ctx, sub); err == nil {
				t.Errorf("accepted unstorable subscriber %+v", sub)
			}
		}
	}
	if subs, err := store.ListSubscribers(ctx); err != nil || len(subs) != 0 {
		t.Fatalf("invalid subscribers persisted: %d %v", len(subs), err)
	}
	_, err := mgr.Subscribe(ctx, Subscriber{ID: "café", URL: "https://8.8.8.8/café", Secret: "clé"})
	mustOK(t, err)
}

func TestUnsubscribeRefusesUnstorableID(t *testing.T) {
	mgr := New(NewMemoryStore(), Options{})
	for _, id := range []string{"bad\x00id", "bad\xffid"} {
		if err := mgr.Unsubscribe(context.Background(), id); err == nil {
			t.Errorf("accepted unstorable id %q", id)
		}
	}
}
