// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package auth

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/joinsider/pulsequorum/internal/cluster"
)

// Access tokens are JWTs authenticated with HMAC-SHA-256 (ADR 0050,
// FA-AUTH-02). EdDSA (ADR 0008) remains for clusters below command level 18
// and for keys created before. The implementation is deliberately small: the
// stored key names the algorithm, fixed header, strict claim checks; anything
// unexpected is rejected.
const (
	algEdDSA    = cluster.SigningAlgEdDSA
	algHS256    = cluster.SigningAlgHS256
	hmacKeySize = sha256.Size
	jwtTyp      = "JWT"
	Issuer      = "pulsequorum"
	Audience    = "pulsequorum"
	AccessTTL   = 15 * time.Minute
	clockLeeway = 30 * time.Second
	maxJWTLen   = 4096
)

// ErrInvalidToken is returned for every token that must not be accepted. The
// reason is not exposed to callers.
var ErrInvalidToken = errors.New("invalid access token")

// Claims are the access token claims.
type Claims struct {
	Issuer    string   `json:"iss"`
	Audience  string   `json:"aud"`
	Subject   string   `json:"sub"` // user ID
	TenantID  string   `json:"tid"`
	Roles     []string `json:"roles"`
	IssuedAt  int64    `json:"iat"`
	NotBefore int64    `json:"nbf"`
	ExpiresAt int64    `json:"exp"`
	ID        string   `json:"jti"`
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
	Kid string `json:"kid"`
}

// TokenKey is one access token key. The algorithm belongs to the key and is
// never taken from a token.
type TokenKey struct {
	Alg string
	// Secret signs: the Ed25519 private key or the HMAC key. It is nil for a
	// retired EdDSA key, which only verifies.
	Secret []byte
	// Public is the Ed25519 public key; empty for HS256.
	Public ed25519.PublicKey
}

// newTokenKey creates the key material for a new signing key.
func newTokenKey(alg string) (TokenKey, error) {
	switch alg {
	case algHS256:
		secret := make([]byte, hmacKeySize)
		if _, err := rand.Read(secret); err != nil {
			return TokenKey{}, err
		}
		return TokenKey{Alg: alg, Secret: secret, Public: ed25519.PublicKey{}}, nil
	case algEdDSA:
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return TokenKey{}, err
		}
		return TokenKey{Alg: alg, Secret: priv, Public: pub}, nil
	}
	return TokenKey{}, fmt.Errorf("unsupported signing algorithm %q", alg)
}

func (k TokenKey) canSign() bool {
	switch k.Alg {
	case algHS256:
		return len(k.Secret) == hmacKeySize
	case algEdDSA:
		return len(k.Secret) == ed25519.PrivateKeySize
	}
	return false
}

func (k TokenKey) sign(input []byte) []byte {
	if k.Alg == algHS256 {
		m := hmac.New(sha256.New, k.Secret)
		m.Write(input)
		return m.Sum(nil)
	}
	return ed25519.Sign(ed25519.PrivateKey(k.Secret), input)
}

func (k TokenKey) verify(input, sig []byte) bool {
	switch k.Alg {
	case algHS256:
		return len(k.Secret) == hmacKeySize && hmac.Equal(sig, k.sign(input))
	case algEdDSA:
		return len(k.Public) == ed25519.PublicKeySize && ed25519.Verify(k.Public, input, sig)
	}
	return false
}

// SignAccessToken returns a signed token for the claims.
func SignAccessToken(kid string, key TokenKey, c Claims) (string, error) {
	if kid == "" || !key.canSign() {
		return "", errors.New("sign access token: invalid signing key")
	}
	header, err := json.Marshal(jwtHeader{Alg: key.Alg, Typ: jwtTyp, Kid: kid})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding
	signingInput := b64.EncodeToString(header) + "." + b64.EncodeToString(payload)
	return signingInput + "." + b64.EncodeToString(key.sign([]byte(signingInput))), nil
}

// KeyLookup returns the key for a key ID, or false if the key is unknown or no
// longer valid for verification.
type KeyLookup func(kid string) (TokenKey, bool)

// VerifyAccessToken checks signature, header and claims at now and returns the
// claims. Every failure is ErrInvalidToken.
func VerifyAccessToken(token string, keys KeyLookup, now time.Time) (Claims, error) {
	if len(token) > maxJWTLen {
		return Claims{}, ErrInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, ErrInvalidToken
	}
	b64 := base64.RawURLEncoding
	var h jwtHeader
	if err := strictUnmarshal(b64, parts[0], &h); err != nil {
		return Claims{}, ErrInvalidToken
	}
	if h.Typ != jwtTyp || h.Kid == "" {
		return Claims{}, ErrInvalidToken
	}
	// The header is not trusted to choose the algorithm: it has to name the
	// one of the stored key.
	key, ok := keys(h.Kid)
	if !ok || h.Alg != key.Alg {
		return Claims{}, ErrInvalidToken
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || !key.verify([]byte(parts[0]+"."+parts[1]), sig) {
		return Claims{}, ErrInvalidToken
	}
	var c Claims
	if err := strictUnmarshal(b64, parts[1], &c); err != nil {
		return Claims{}, ErrInvalidToken
	}
	n := now.Unix()
	leeway := int64(clockLeeway / time.Second)
	switch {
	case c.Issuer != Issuer, c.Audience != Audience:
		return Claims{}, ErrInvalidToken
	case c.Subject == "", c.TenantID == "", len(c.Roles) == 0:
		return Claims{}, ErrInvalidToken
	case c.ExpiresAt <= n-leeway, c.NotBefore > n+leeway, c.IssuedAt > n+leeway:
		return Claims{}, ErrInvalidToken
	case c.ExpiresAt-c.IssuedAt > int64(AccessTTL/time.Second):
		return Claims{}, ErrInvalidToken
	}
	for _, r := range c.Roles {
		if !ValidRole(Role(r)) {
			return Claims{}, ErrInvalidToken
		}
	}
	return c, nil
}

// strictUnmarshal decodes one base64url JSON segment and rejects unknown
// fields and trailing data.
func strictUnmarshal(enc *base64.Encoding, segment string, v any) error {
	raw, err := enc.DecodeString(segment)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	// More() misses a stray '}' or ']'; only EOF is acceptable after the value.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing data")
	}
	return nil
}

// ValidRole reports whether r is one of the four roles (FA-AUTH-09).
func ValidRole(r Role) bool {
	switch r {
	case RolePlatformAdmin, RoleTenantAdmin, RoleTenantEditor, RoleTenantViewer:
		return true
	}
	return false
}
