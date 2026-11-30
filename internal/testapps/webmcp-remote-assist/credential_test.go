package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestJoinTokenExchangesOnceEvenPastTheGuard(t *testing.T) {
	_, a := newTestApp(t)
	s := a.createSession()
	if _, _, ok := a.exchangeJoin(s.joinToken); !ok {
		t.Fatal("the first exchange failed")
	}
	if _, cookie, ok := a.exchangeJoin(s.joinToken); ok || cookie != "" {
		t.Fatal("a second exchange of the same token minted an operator cookie")
	}
}

func TestExpiredSupportCookieAuthorizesNothing(t *testing.T) {
	_, a := newTestApp(t)
	v := a.mintSupportCookie()
	req := httptest.NewRequest("GET", "/support", nil)
	req.AddCookie(&http.Cookie{Name: supportCookieName, Value: v})
	if !a.authorizeSupport(req) {
		t.Fatal("a fresh support cookie was refused")
	}
	a.mu.Lock()
	a.supporters[v] = time.Now().Add(-time.Second)
	a.mu.Unlock()
	if a.authorizeSupport(req) {
		t.Fatal("an expired support cookie authorized")
	}
}
