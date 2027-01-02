package jwskey

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"maps"
	"math/big"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantEq(t *testing.T, got, want any, label ...string) {
	t.Helper()
	if got != want {
		t.Fatalf("%sgot %v, want %v", strings.Join(append(label, ""), ": "), got, want)
	}
}

func TestPublicKeyToJWK(t *testing.T) {
	for _, tc := range []struct {
		curve elliptic.Curve
		crv   string
		alg   string
		size  int
	}{
		{elliptic.P256(), "P-256", "ES256", 32},
		{elliptic.P384(), "P-384", "ES384", 48},
		{elliptic.P521(), "P-521", "ES512", 66},
	} {
		priv, err := ecdsa.GenerateKey(tc.curve, rand.Reader)
		must(t, err)
		jwk, alg, size, err := PublicKeyToJWK(&priv.PublicKey)
		must(t, err)
		wantEq(t, alg, tc.alg)
		wantEq(t, size, tc.size)
		wantEq(t, jwk["kty"], "EC")
		wantEq(t, jwk["crv"], tc.crv)
		_, hasPriv := jwk["d"]
		wantEq(t, hasPriv, false, "JWK must not leak private member d")
		xb, err := base64.RawURLEncoding.DecodeString(jwk["x"].(string))
		must(t, err)
		yb, err := base64.RawURLEncoding.DecodeString(jwk["y"].(string))
		must(t, err)
		wantEq(t, len(xb), tc.size)
		wantEq(t, len(yb), tc.size)
	}
	edPub, _, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	jwk, alg, size, err := PublicKeyToJWK(edPub)
	must(t, err)
	wantEq(t, alg, "EdDSA")
	wantEq(t, size, ed25519.PublicKeySize)
	wantEq(t, jwk["kty"], "OKP")
	wantEq(t, jwk["crv"], "Ed25519")

	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	p224Priv, err := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	must(t, err)
	for _, tc := range []struct {
		name string
		pub  any
		want string
	}{
		{"nil", nil, "unsupported key type"},
		{"rsa", &rsaPriv.PublicKey, "unsupported key type"},
		{"nil ecdsa", (*ecdsa.PublicKey)(nil), "no curve"},
		{"nil curve", &ecdsa.PublicKey{X: big.NewInt(1), Y: big.NewInt(2)}, "no curve"},
		{"p224", &p224Priv.PublicKey, "unsupported EC curve"},
		{"nil coords", &ecdsa.PublicKey{Curve: elliptic.P256()}, "nil coordinates"},
		{"off-curve", &ecdsa.PublicKey{Curve: elliptic.P256(), X: big.NewInt(1), Y: big.NewInt(2)}, "not a valid point"},
		{"short ed25519", ed25519.PublicKey([]byte{1, 2, 3}), "invalid Ed25519"},
	} {
		_, _, _, err := PublicKeyToJWK(tc.pub)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("PublicKeyToJWK(%s) = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestThumbprint(t *testing.T) {
	ec := map[string]any{
		"kty": "EC", "crv": "P-256",
		"x": "f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU",
		"y": "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0",
	}
	tp1 := Thumbprint(ec)
	ecWithExtras := maps.Clone(ec)
	ecWithExtras["kid"], ecWithExtras["use"], ecWithExtras["alg"] = "ignored", "sig", "ES256"
	wantEq(t, Thumbprint(ecWithExtras), tp1)
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU","y":"x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"}`))
	wantEq(t, tp1, base64.RawURLEncoding.EncodeToString(sum[:]))

	okp := map[string]any{"kty": "OKP", "crv": "Ed25519", "x": "11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo", "kid": "x"}
	okpSum := sha256.Sum256([]byte(`{"crv":"Ed25519","kty":"OKP","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"}`))
	wantEq(t, Thumbprint(okp), base64.RawURLEncoding.EncodeToString(okpSum[:]))
}

func TestECDSADERToJOSE(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	digest := sha256.Sum256([]byte("jwskey"))
	der, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	must(t, err)
	jose, err := ECDSADERToJOSE(der, elliptic.P256())
	must(t, err)
	wantEq(t, len(jose), 64)
	wantEq(t, ecdsa.Verify(&priv.PublicKey, digest[:], new(big.Int).SetBytes(jose[:32]), new(big.Int).SetBytes(jose[32:])), true, "verify r||s")

	smallDER, err := asn1.Marshal(struct{ R, S *big.Int }{big.NewInt(1), big.NewInt(2)})
	must(t, err)
	smallJOSE, err := ECDSADERToJOSE(smallDER, elliptic.P256())
	must(t, err)
	wantEq(t, len(smallJOSE) == 64 && smallJOSE[0] == 0 && smallJOSE[31] == 1 && smallJOSE[32] == 0 && smallJOSE[63] == 2, true, "leading-zero r||s padding")

	n := elliptic.P256().Params().N
	zeroR, _ := asn1.Marshal(struct{ R, S *big.Int }{big.NewInt(0), big.NewInt(1)})
	geNR, _ := asn1.Marshal(struct{ R, S *big.Int }{new(big.Int).Set(n), big.NewInt(1)})
	negS, _ := asn1.Marshal(struct{ R, S *big.Int }{big.NewInt(1), big.NewInt(-1)})
	for _, tc := range []struct {
		name  string
		der   []byte
		curve elliptic.Curve
		want  string
	}{
		{"nil curve", der, nil, "curve is nil"},
		{"malformed", []byte{0x30, 0x01}, elliptic.P256(), "decoding ECDSA"},
		{"trailing", append(append([]byte(nil), der...), 0x00), elliptic.P256(), "trailing"},
		{"zero R", zeroR, elliptic.P256(), "out of curve order"},
		{"R == N", geNR, elliptic.P256(), "out of curve order"},
		{"negative S", negS, elliptic.P256(), "out of curve order"},
	} {
		_, err := ECDSADERToJOSE(tc.der, tc.curve)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("ECDSADERToJOSE(%s) = %v, want %q", tc.name, err, tc.want)
		}
	}
}
