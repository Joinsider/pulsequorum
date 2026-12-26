# Client certificates (mTLS) for HTTP monitors

If the target of an HTTP monitor requests a client certificate during the TLS handshake, the monitor sends the configured certificate (requirements specification FA-CHK-16, ADR 0042). If the target does not request one, nothing changes. The certificate is sent only to the host of the monitor URL.

## Supported formats

- **Certificate:** PEM with `CERTIFICATE` blocks. The first block is the leaf certificate; it may be followed by up to seven intermediate certificates.
- **Private key:** exactly one unencrypted PEM key, as PKCS#8 (`PRIVATE KEY`), PKCS#1 (`RSA PRIVATE KEY`) or SEC 1 (`EC PRIVATE KEY`). An `EC PARAMETERS` block before it is allowed.
- **Key types:** RSA with at least 2048 bits, ECDSA P-256 and P-384, Ed25519.
- **Not supported:** PKCS#12 (`.p12`, `.pfx`) and encrypted keys. If the certificate has an "Extended Key Usage" extension, it must allow client authentication.

## Converting with openssl

Split a PKCS#12 file into certificate and key (the password is prompted for):

```bash
openssl pkcs12 -in client.p12 -clcerts -nokeys -out cert.pem
openssl pkcs12 -in client.p12 -nocerts -nodes -out key.pem
```

Decrypt an encrypted key (the passphrase is prompted for):

```bash
openssl pkey -in key-enc.pem -out key.pem
```

The file `key.pem` is then stored unencrypted on the disk. After importing it, delete it or store it securely.

## Behavior

- **Redirects:** The certificate is sent only to the same hostname as the monitor URL (a different port or the scheme `http`/`https` is allowed). If the target redirects to a different hostname and that hostname requires a certificate, the check fails with the message "it is sent only to …" (error class `tls`).
- **Expiry:** If the expiry date is within `tlsExpiryWarningDays` (default 14), the result is DEGRADED ("client certificate expires in N days"). If the certificate has expired or is not yet valid, the result is DOWN with error class `tls`, without establishing a connection.
- **Rejection:** If the server rejects the certificate, the message is "client certificate rejected by server: …". If the server requires a certificate but none is configured, the message says "none is configured".
- **Details:** Every result contains `clientCertSubject`, `clientCertIssuer`, `clientCertNotAfter` and `clientCertSent` (whether the certificate was actually sent).
- `ignoreTlsErrors` has no effect on the client certificate.

## Rolling update

The API accepts `clientCertificate` only as long as every voter reports the capability `http-client-cert`. If a voter is older, the API responds with 422 and names the voters that still need to be updated ("cluster upgrade in progress"). Order: first update all voters, then create monitors with a client certificate. Probes without the capability do not block. Older probes report such monitors as a configuration error (error class `internal`) until they are updated.

## Security

- The private key is stored encrypted (ADR 0015, AES-256-GCM).
- In the API it appears as `***`. If a monitor is saved with `***` and the same certificate, the stored key is kept.
- Probes receive the resolved configuration over mTLS and keep it in memory only.
- The key is in memory only while a check is running. It never appears in logs, messages or API responses.
- The certificate without the key is not secret and is shown in plain text.
- Recommendation: use a separate client certificate with a short lifetime for each monitor.
