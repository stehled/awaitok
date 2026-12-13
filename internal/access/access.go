// Package access authenticates signed gateway assertions for one listener.
package access

import (
	"awaitok/internal/catalog"
	"errors"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

var denied = errors.New("invalid Access assertion")

func Verifier(config catalog.Access, channel catalog.Channel) func(*http.Request) (catalog.Principal, error) {
	header := config.AssertionHeader()
	return func(r *http.Request) (catalog.Principal, error) {
		if len(r.Header.Values(header)) != 1 {
			return catalog.Principal{}, denied
		}
		var claims struct {
			jwt.RegisteredClaims
			Email string `json:"email"`
			Type  string `json:"type"`
		}
		_, err := jwt.ParseWithClaims(r.Header.Get(header), &claims, func(token *jwt.Token) (any, error) {
			id, _ := token.Header["kid"].(string)
			key := config.PublicKeys[id]
			if key == nil {
				return nil, denied
			}
			return key, nil
		}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(config.Issuer), jwt.WithAudience(channel.Audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
		if err != nil || claims.IssuedAt == nil || len(claims.Audience) != 1 || strings.TrimSpace(claims.Subject) == "" {
			return catalog.Principal{}, denied
		}
		if config.Provider != "jwt" && (claims.Type != "app" || strings.TrimSpace(claims.Email) == "") {
			return catalog.Principal{}, denied
		}
		return catalog.Principal{Issuer: claims.Issuer, Subject: claims.Subject}, nil
	}
}
