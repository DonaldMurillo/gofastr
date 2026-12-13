package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestVerify_RejectsDuplicateFields pins that a header with two `t=` or
// two `v1=` fields is rejected wholesale. Last-wins parsing would let a
// proxy/attacker pair a valid timestamp with a bogus signature (or vice
// versa) by appending a second copy of the field. Unknown fields are
// still tolerated (forward-compat).
func TestVerify_RejectsDuplicateFields(t *testing.T) {
	secret := "top-secret"
	body := []byte(`{"event":"payment.succeeded"}`)
	now := time.Now().Unix()
	valid := SignWithTimestamp(secret, now, "", "", body)

	cases := map[string]string{
		"duplicate-t":              "t=1," + valid,
		"duplicate-v1":             valid + ",v1=deadbeef",
		"repeat-after-extra-field": valid + ",kid=key-2,v1=deadbeef",
		"whitespace-t":             valid + ", t=1",
		"whitespace-v1":            valid + ",\tv1=deadbeef",
		"interleaved-repeat":       strings.Replace(valid, ",v1=", ", t=1,kid=key-2,v1=", 1),
	}
	for name, header := range cases {
		t.Run(name, func(t *testing.T) {
			if VerifyTimestamped(secret, header, "", "", body, time.Hour) {
				t.Fatalf("VerifyTimestamped accepted ambiguous header %q", header)
			}
		})
	}

	timestamp, mac, _ := strings.Cut(valid, ",")
	for name, header := range map[string]string{
		"trailing-field":    valid + ",kid=key-2",
		"interleaved-field": timestamp + ",kid=key-2," + mac,
		"leading-field":     "kid=key-2, " + valid,
		"reordered-fields":  mac + "," + timestamp,
		"decorated-time":    strings.Replace(valid, "t=", "t=+0", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if !VerifyTimestamped(secret, header, "", "", body, time.Hour) {
				t.Fatalf("VerifyTimestamped rejected compatible header %q", header)
			}
		})
	}
}

// TestSignature_ValidSignatureAccepted verifies that a correctly signed
// payload passes verification.
func TestSignature_ValidSignatureAccepted(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"event":"test"}`)

	sig := SignWithTimestamp(secret, time.Now().Unix(), "", "", body)
	if !VerifyTimestamped(secret, sig, "", "", body, 5*time.Minute) {
		t.Errorf("VerifyTimestamped rejected valid signature")
	}
}

// TestSignature_WrongSecretRejected verifies that a signature with the
// wrong secret is rejected. Attack: forging webhook signatures.
func TestSignature_WrongSecretRejected(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	sig := SignWithTimestamp("correct-secret", time.Now().Unix(), "", "", body)

	if VerifyTimestamped("wrong-secret", sig, "", "", body, 5*time.Minute) {
		t.Errorf("SECURITY: [signature] VerifyTimestamped accepted signature with wrong secret. Attack: webhook signature forgery.")
	}
}

// TestSignature_ExpiredTimestampRejected verifies that old timestamps
// are rejected. Attack: replaying old webhook signatures.
func TestSignature_ExpiredTimestampRejected(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"event":"test"}`)

	// Sign with a timestamp 10 minutes ago
	oldSig := SignWithTimestamp(secret, time.Now().Add(-10*time.Minute).Unix(), "", "", body)

	if VerifyTimestamped(secret, oldSig, "", "", body, 5*time.Minute) {
		t.Errorf("SECURITY: [signature] VerifyTimestamped accepted expired timestamp (10min old, tolerance=5min). Attack: webhook replay.")
	}
	t.Run("one-minute-and-one-hour-windows", func(t *testing.T) {
		secret := "topsecret"
		body := []byte(`{"k":1}`)
		header := SignWithTimestamp(secret, time.Now().Add(-10*time.Minute).Unix(), "", "", body)
		if !VerifyTimestamped(secret, header, "", "", body, time.Hour) {
			t.Error("VerifyTimestamped rejected a 10-minute-old signature inside a 1-hour tolerance")
		}
		if VerifyTimestamped(secret, header, "", "", body, time.Minute) {
			t.Error("VerifyTimestamped accepted a 10-minute-old signature outside a 1-minute tolerance")
		}
	})
}

// TestSignature_TamperedBodyRejected verifies that modifying the body
// invalidates the signature. Attack: modifying webhook payload.
func TestSignature_TamperedBodyRejected(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"event":"test"}`)

	sig := SignWithTimestamp(secret, time.Now().Unix(), "", "", body)
	tamperedBody := []byte(`{"event":"admin","role":"superuser"}`)

	if VerifyTimestamped(secret, sig, "", "", tamperedBody, 5*time.Minute) {
		t.Errorf("SECURITY: [signature] VerifyTimestamped accepted signature for tampered body. Attack: payload modification bypasses signature.")
	}
}

// TestSignature_InvalidHeaderFormatRejected verifies that malformed
// signature headers are rejected.
func TestSignature_InvalidHeaderFormatRejected(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"event":"test"}`)

	for _, header := range []string{"", "invalid", "t1.not-a-number.sig", "12345"} {
		if VerifyTimestamped(secret, header, "", "", body, 5*time.Minute) {
			t.Errorf("SECURITY: [signature] VerifyTimestamped accepted malformed header %q. Attack: signature bypass via malformed header.", header)
		}
	}
}

// TestSignature_FutureTimestampRejected verifies that future timestamps
// beyond tolerance are rejected. Attack: pre-generating signatures for
// future use.
func TestSignature_FutureTimestampRejected(t *testing.T) {
	secret := "test-secret"
	body := []byte(`{"event":"test"}`)

	// Sign with a timestamp 10 minutes in the future
	futureSig := SignWithTimestamp(secret, time.Now().Add(10*time.Minute).Unix(), "", "", body)

	if VerifyTimestamped(secret, futureSig, "", "", body, 5*time.Minute) {
		t.Errorf("SECURITY: [signature] VerifyTimestamped accepted future timestamp (10min ahead, tolerance=5min). Attack: pre-generated future signature.")
	}
}

func TestSignatureRejectsWrongMAC(t *testing.T) {
	body := []byte(`{"event":"test"}`)
	for _, key := range []string{"first-key", "second-key"} {
		signature := SignWithTimestamp(key, time.Now().Unix(), "created", "delivery-1", body)
		if !VerifyTimestamped(key, signature, "created", "delivery-1", body, time.Minute) {
			t.Fatal("valid signature was rejected")
		}
		if VerifyTimestamped("wrong-key", signature, "created", "delivery-1", body, time.Minute) {
			t.Fatal("signature under a different key was accepted")
		}
	}
}

func TestVerifyRefusesANewlineInEventOrID(t *testing.T) {
	ts := time.Now().Unix()
	body := []byte(`{}`)
	for _, c := range [][2]string{{"a\nb", "d1"}, {"a", "d\n1"}} {
		h := SignWithTimestamp("s3cret", ts, c[0], c[1], body)
		if VerifyTimestamped("s3cret", h, c[0], c[1], body, time.Minute) {
			t.Errorf("event %q, id %q verified though a newline makes the signed parts ambiguous", c[0], c[1])
		}
	}
}

func TestSSRFRefusesInternalSuffixHosts(t *testing.T) {
	if err := validateSubscriberURL("https://billing.internal/hook", false); err == nil {
		t.Error("a .internal host was accepted")
	}
}

func TestVerifyRefusesARepeatedV1EvenWhenBothMatch(t *testing.T) {
	ts := time.Now().Unix()
	h := SignWithTimestamp("s3cret", ts, "e", "d1", []byte(`{}`))
	_, sig, _ := strings.Cut(h, "v1=")
	if VerifyTimestamped("s3cret", h+",v1="+sig, "e", "d1", []byte(`{}`), time.Minute) {
		t.Error("a header carrying v1= twice verified")
	}
}

// Every inbound verifier refuses repeated HTTP header lines for any header it
// inspects, TimestampedVerifier refuses a present X-GoFastr-Timestamp that
// disagrees with t=, and SignatureFormat.Verify refuses CR/LF in event or id.
func TestVerifiersRefuseAmbiguousHeaders(t *testing.T) {
	const secret = "whsec-test-secret-0123456789" // not-a-secret: test fixture
	body := []byte(`{"event":"order.paid"}`)
	now := time.Now().Unix()
	t.Run("TimestampedVerifier", func(t *testing.T) {
		testTimestampedHeaderAmbiguity(t, secret, now, body)
	})
	t.Run("SignatureFormat", func(t *testing.T) {
		testFormatHeaderAmbiguity(t, secret, now, body)
	})
	t.Run("HMACSHA256Verifier", func(t *testing.T) {
		testHMACHdrAmbiguity(t, secret, body)
	})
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
	if err := v(makeReq(), body); err != nil {
		t.Fatalf("happy path refused: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(http.Header)
	}{
		{"duplicate signature header", func(h http.Header) { h.Add(SignatureHeader, "t=1,v1=deadbeef") }},
		{"duplicate event header", func(h http.Header) { h.Add(EventHeader, "admin.grant") }},
		{"duplicate delivery id header", func(h http.Header) { h.Add(DeliveryIDHeader, "d2") }},
		{"mismatched timestamp header", func(h http.Header) { h.Set("X-GoFastr-Timestamp", strconv.FormatInt(now-600, 10)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := makeReq()
			tc.mutate(r.Header)
			if err := v(r, body); err == nil {
				t.Errorf("TimestampedVerifier accepted %s", tc.name)
			}
		})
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
	for _, tc := range []struct {
		name   string
		mutate func(http.Header)
	}{
		{"duplicate signature header", func(h http.Header) { h.Add(f.Header, "sha256=deadbeef") }},
		{"duplicate timestamp header", func(h http.Header) { h.Add(f.TimestampHeader, "9999999999") }},
		{"duplicate event header", func(h http.Header) { h.Add(EventHeader, "admin.grant") }},
		{"newline in event header", func(h http.Header) {
			h.Set(EventHeader, "a\nb")
			h.Set(DeliveryIDHeader, "d1")
			h.Set(f.Header, f.Sign(secret, now, "a\nb", "d1", body))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := makeHeaders()
			tc.mutate(h)
			if f.Verify(secret, h, body, time.Minute) {
				t.Errorf("SignatureFormat.Verify accepted %s", tc.name)
			}
		})
	}
}

func testHMACHdrAmbiguity(t *testing.T, secret string, body []byte) {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	valid := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	v := HMACSHA256Verifier("X-Hub-Signature-256", "sha256=", secret)

	okReq := httptest.NewRequest(http.MethodPost, "/in", nil)
	okReq.Header.Set("X-Hub-Signature-256", valid)
	if err := v(okReq, body); err != nil {
		t.Fatalf("happy path refused: %v", err)
	}
	dupReq := httptest.NewRequest(http.MethodPost, "/in", nil)
	dupReq.Header.Add("X-Hub-Signature-256", valid)
	dupReq.Header.Add("X-Hub-Signature-256", "sha256=deadbeef")
	if err := v(dupReq, body); err == nil {
		t.Errorf("HMACSHA256Verifier accepted duplicate signature header")
	}
}
