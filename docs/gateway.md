# Authenticate without Cloudflare

Use an authenticating reverse proxy backed by your identity provider.
AwaitOK verifies the signed assertion on every request. The proxy handles
OAuth, browser sessions and MFA. AwaitOK performs no discovery or JWKS fetch.

Replace the access and roles fields of the generated deployment with the
following values, changing the domain, subject and keys for your installation.
An empty key map denies every request.

```json
{
  "access": {
    "provider": "jwt",
    "issuer": "https://id.example.org/realms/awaitok",
    "keys": {},
    "mcp": {"host":"mcp.example.org","listen":"127.0.0.1:8080","audience":"awaitok-agent"},
    "ui": {"host":"ui.example.org","listen":"127.0.0.1:8081","audience":"awaitok-review"}
  },
  "roles": {"operator":[{"issuer":"https://id.example.org/realms/awaitok","subject":"demo"}]}
}
```

| Public HTTPS route | Proxy authentication | Origin | Sole accepted aud |
| --- | --- | --- | --- |
| mcp.example.org/mcp | OAuth delegated user | 127.0.0.1:8080 | awaitok-agent |
| ui.example.org/* | Interactive login with MFA | 127.0.0.1:8081 | awaitok-review |

1. Configure separate clients and restrict which client can obtain each
   [audience](https://www.rfc-editor.org/rfc/rfc8725.html#section-3.9).
   An agent must never exchange its token for a review assertion. Reject
   unmatched hosts. Never route a bearer-only login to the review listener.
2. Configure the gateway to remove client-supplied assertion headers and
   inject exactly one `X-AwaitOK-Assertion` containing the compact signed JWT
   without a Bearer prefix. Preserve the public Host and browser Origin.
   Disable caching and streaming response buffering. Keep both origins private.
3. Require RS256 and a known kid. Set access.keys[kid] to the output of
   `openssl rsa -pubin -in issuer.pem -RSAPublicKey_out -outform DER | openssl base64 -A`
   for the trusted RSA public key (2048 bits minimum). Pin new keys before rotation.
   The JWT needs exact iss, nonempty sub, a single aud, iat and exp.
   If present, nbf must have passed. Multi-audience tokens fail.
   If your IdP cannot produce this profile, issue a dedicated short-lived
   assertion at the trusted gateway and pin that gateway's issuer and key.
4. Reuse the same signed UI assertion for the form GET and POST. CSRF
   validation binds to its bytes. Reload the form after token renewal.
   Map roles by exact issuer and subject. Test both routes with valid tokens
   and confirm a token for the other audience returns HTTP 401.

Omitting provider selects Cloudflare and requires its app assertion and email.
The two header formats are mutually exclusive.
