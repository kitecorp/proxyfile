package conformance

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The battery's tokens, for a file whose auth.jwt verifies them with keys at a URL
// (conformance/testdata/request-limit-keys.yaml): tokenIssuer and tokenAudience are the iss and aud that file accepts,
// and keysURL the URL it fetches the keys from, which the stub's keys server answers in the proxy's network namespace
// (stub keys) on keysPort. A row writes withToken in a header's value where the run's token goes.
const (
	tokenIssuer   = "https://login.example.com"
	tokenAudience = "api.example.com"
	keysPort      = "8443"
	keysURL       = "https://127.0.0.1:" + keysPort + "/jwks.json"
	withToken     = "{token}"
)

// signedToken makes a signing key for one run, writes its public half as a JSON Web Key Set to jwks.json in dir, the
// folder mounted at /etc/gateway/jwt, which the keys server serves, and returns a token the key signs with RS256 for
// tokenIssuer and tokenAudience. The token expires a day after the run starts, so a clock in the container's virtual
// machine a little behind the host's still accepts it. The key is made for this run alone and removed with dir.
func signedToken(t testing.TB, dir string) string {
	key := newKey(t)
	encode := base64.RawURLEncoding.EncodeToString
	set, err := json.Marshal(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "battery", "alg": "RS256",
		"use": "sig", "n": encode(key.N.Bytes()), "e": encode(big.NewInt(int64(key.E)).Bytes())}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "jwks.json")
	if err := os.WriteFile(path, set, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	claims, err := json.Marshal(map[string]any{"iss": tokenIssuer, "aud": tokenAudience, "sub": "battery",
		"exp": time.Now().Add(24 * time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	signed := encode([]byte(`{"alg":"RS256","kid":"battery","typ":"JWT"}`)) + "." + encode(claims)
	sum := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + encode(signature)
}

// tokened returns r with the world's token in place of withToken in each header value and in the second request a
// raw request writes on its connection (request.then), or r itself when none holds it.
func (w *world) tokened(r request) request {
	r.then = strings.ReplaceAll(r.then, withToken, w.files.token)
	for _, value := range r.headers {
		if strings.Contains(value, withToken) {
			r.headers = maps.Clone(r.headers)
			for name, value := range r.headers {
				r.headers[name] = strings.ReplaceAll(value, withToken, w.files.token)
			}
			return r
		}
	}
	return r
}
