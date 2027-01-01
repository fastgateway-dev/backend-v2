# ML-DSA certificates and ML-DSA client certificates

**Status:** approved design, not implemented. Targets v0.8.0, together with the ECDH curves work.

## Goal

Let FastGateway issue post-quantum (ML-DSA, FIPS 204) certificates through its cert-manager integration, serve them on Envoy Gateway 1.10 domains, and let a domain accept ML-DSA client certificates for mutual TLS. The feature is experimental and opt-in, meant for internal clients that support ML-DSA. It is never a default.

ML-KEM is out of scope here: it is a key exchange, not a certificate algorithm, and Envoy Gateway 1.10 already uses `X25519MLKEM768` by default (see `2027-01-01-pqc-ecdh-curves-and-http3-mtls-design.md`).

## Background

Facts checked in upstream source on 2027-01-01. None of them has been exercised on a live cluster yet; the e2e tests in section 4 are the first runtime check.

**cert-manager v1.22.0** (latest release)
- `privateKey.algorithm: MLDSA` with `size: 44 | 65 | 87` (ML-DSA-44/65/87). If `size` is unset, cert-manager uses 44. `encoding` and `signatureAlgorithm` must be unset for ML-DSA; keys are always PKCS#8 seed-only.
- Behind the `MLDSAPrivateKeys` feature gate: alpha, off by default, and it must be enabled on both the controller and the webhook. With the gate off, the webhook rejects ML-DSA Certificates and CertificateRequests.
- Only the SelfSigned and CA issuers sign ML-DSA certificates. ACME does not: no public CA issues ML-DSA. Mixed chains (classical leaf under an ML-DSA CA and the reverse) are supported. Composite/hybrid certificates are not.
- Design doc: `design/20261007.mldsa-private-keys.md` in the cert-manager repository.

**Envoy 1.40.2** (Envoy Gateway 1.10.1), BoringSSL `0.20260929.0`
- BoringSSL parses ML-DSA seed-only private keys by default (`GetDefaultEVPAlgorithms`) and puts `SSL_SIGN_ML_DSA_44/65/87` first in its default *signing* list. Envoy's certificate check (`source/common/tls/context_impl.cc`) validates RSA and ECDSA specifically and lets other key types through outside FIPS mode. So Envoy can serve an ML-DSA server certificate and sign the handshake with it.
- FIPS builds of Envoy reject anything but RSA and ECDSA.
- BoringSSL's default *verify* list has no ML-DSA, so by default Envoy rejects an ML-DSA client certificate's CertificateVerify. BoringSSL can verify ML-DSA signatures on certificates (`x509_digest_verify_init`).
- Envoy applies `signature_algorithms` with `SSL_CTX_set1_sigalgs_list`, which sets the signing **and** the verify preferences from one list. BoringSSL's names are `mldsa44`, `mldsa65`, `mldsa87`.

**Envoy Gateway**
- 1.10.1 is built with Go 1.27.5. Its TLS Secret check (`internal/gatewayapi/tls.go`: `x509.ParsePKCS8PrivateKey`, `tls.X509KeyPair`) accepts ML-DSA keys and certificates. `signatureAlgorithms` from a ClientTrafficPolicy passes through to Envoy unchanged.
- 1.7.5, 1.8.4 and 1.9.5 are built with Go 1.26, which can't parse ML-DSA keys, so they reject an ML-DSA TLS Secret before Envoy sees it.

**Clients:** no mainstream browser accepts ML-DSA server certificates. Go 1.27 and OpenSSL 3.5+ do.

**FastGateway today**
- The UI offers RSA and ECDSA for self-signed CA issuers and managed certificates. The backend doesn't check `keyAlgorithm`; any string reaches cert-manager.
- Issuers and Certificates are applied on the control-plane cluster; `certdist` copies issued Secrets into each project's tenant cluster.
- The backend module is on Go 1.26. It parses certificates in `certdist` (expiry), `managed_certificate_service.go` (CSR check, expiry), `domain_mtls.go` and `clients/client_auth.go` (CA upload).
- The certificate e2e suite installs cert-manager v1.16.2.

## 1. Issuing ML-DSA certificates

- **Where:** self-signed CA issuers (root CA key) and managed certificates (leaf key, server and client). Not ACME issuers.
- **What FastGateway sends:** `privateKey.algorithm: MLDSA` and `size` 44, 65 or 87 from a new "Parameter set" choice, default **65** (FastGateway never relies on cert-manager's default of 44). No `encoding` or `signatureAlgorithm`. In CSR key mode (client certificates only) the backend accepts an ML-DSA CSR.
- **Backend checks:** `keyAlgorithm` is one of `RSA`, `ECDSA`, `MLDSA`; anything else is a 400. For `MLDSA`, `keySize` must be 44, 65 or 87. RSA and ECDSA rules are unchanged.
- **Go 1.27:** the backend module moves from Go 1.26 to Go 1.27 so its own parsing (CSR check, expiry, CA uploads) handles ML-DSA.
- **cert-manager not ready:** FastGateway can't read cert-manager's feature gates. With the gate off or cert-manager older than 1.22, the webhook rejects the Certificate, and FastGateway shows the certificate as failed with cert-manager's message, as it does for any failed issuance. Help text on the form: *"Needs cert-manager 1.22 or later with the MLDSAPrivateKeys feature gate on."*

## 2. Where ML-DSA can be used, and the version check

- **Capability:** `mldsaCertificates`, on for EG ≥ 1.10, exposed to the frontend, off when the version is unknown.
- **Managed certificates (project level):** creating one with `MLDSA` on a project whose cluster lacks the capability returns 400 `ML-DSA certificates need Envoy Gateway 1.10 or later.` It uses the shared gate check from the EG 1.10 work: only a new or changed value is rejected. The UI greys ML-DSA out with the usual version note.
- **Self-signed CA issuers (admin level):** no version check, since issuers belong to no single project. An ML-DSA issuer shows *"Only projects on Envoy Gateway 1.10 or later can use certificates from this CA."* Granting it to a project on an older version works, with the same warning.
- **Serving and trusting:** server certificates are distributed and attached to the Gateway listener as today. The domain mTLS CA upload and client attachments accept an ML-DSA CA certificate once the backend is on Go 1.27.
- **Classical leaf under an ML-DSA CA on EG 1.7–1.9:** not blocked, not tested, documented as unsupported. Cost if wrong: the domain fails to load the certificate and Envoy Gateway's status reports it.
- **Browser warning** on every ML-DSA choice: *"Experimental: browsers don't accept ML-DSA certificates yet. Use it only for clients that support ML-DSA, such as Go 1.27 or OpenSSL 3.5+."*

## 3. Accepting ML-DSA client certificates on a domain

- **Setting:** `mtls.acceptMLDSAClientCertificates` (bool) in domain settings. FastGateway owns the resulting list.
- **Rendering:** when on, the ClientTrafficPolicy builder writes `tls.signatureAlgorithms`:
  `mldsa65, mldsa44, mldsa87, ecdsa_secp256r1_sha256, rsa_pss_rsae_sha256, rsa_pkcs1_sha256, ecdsa_secp384r1_sha384, rsa_pss_rsae_sha384, rsa_pkcs1_sha384, rsa_pss_rsae_sha512, rsa_pkcs1_sha512`.
  That is ML-DSA followed by BoringSSL's default classical verify list (without SHA-1). When off, nothing is written and Envoy keeps its defaults; existing domains render byte for byte as before.
- **Checks:**
  - without mTLS: 400 `ML-DSA client certificates need mutual TLS to be on.`
  - capability `mldsaCertificates`, same new-or-changed rule as section 2;
  - with a stored custom `tls.signatureAlgorithms`: 400 `Remove the custom signature algorithms to use ML-DSA client certificates: they would replace them.`
- **Settings page:** a switch in the mTLS section under Enable mTLS, `Accept ML-DSA client certificates (experimental)`, help text *"Lets clients authenticate with ML-DSA certificates, in addition to RSA and ECDSA. The CA that signs them must be one of this domain's client CAs. Needs Envoy Gateway 1.10 or later."* Greyed out with the version note below EG 1.10 or when unknown. Disabled with `This domain sets its own signature algorithms.` when a custom list is stored; the page keeps the stored list. The domain detail page shows the setting when on.
- **Effect on signing:** the same list sets what Envoy signs with. RSA or ECDSA server certificates sign as before; an ML-DSA server certificate signs with ML-DSA when the client offers it.

## 4. Testing and docs

**Backend unit tests**
- algorithm and size table: `MLDSA` 44/65/87 pass, `MLDSA` 2048 fails, unknown algorithms 400;
- golden files: CA and leaf Certificates with `algorithm: MLDSA, size: 65` and no `encoding`/`signatureAlgorithm`; a ClientTrafficPolicy with the ML-DSA list; existing goldens unchanged;
- version and conflict checks: create on EG 1.9 rejected, unchanged value after a downgrade saves, unknown version rejected, flag without mTLS or with a custom list rejected;
- Go 1.27 parsing: ML-DSA CSR accepted, expiry read from an ML-DSA certificate, ML-DSA CA upload accepted.

**E2E (certificate suite)**
- cert-manager v1.16.2 → v1.22.0 with `MLDSAPrivateKeys=true` on controller and webhook.
- EG 1.10.1:
  1. ML-DSA-65 self-signed CA and ML-DSA-65 server certificate on a domain; a Go 1.27 client that trusts only that CA connects and sees an ML-DSA-65 leaf (in TLS 1.3 that also proves Envoy signed with ML-DSA).
  2. ML-DSA client certificate with mTLS on that CA and the switch on → 200. Switch off → handshake fails. A classical client certificate still works with the switch on.
- EG 1.7–1.9: creating an ML-DSA certificate returns the 400.

**Frontend:** helper tests for the algorithm/size options and the switch payload; a page test for the switch's disabled states; the verify gate.

**Docs (at release):** site certificates page (ML-DSA, the cert-manager 1.22 gate, browser support, EG version support), site mTLS page (the switch), release notes (the ML-DSA option; the Go 1.27 move for anyone building the backend).

## Order of work

1. Backend PR, including the Go 1.27 move and e2e.
2. Frontend PR.
3. Docs at release (v0.8.0).

## Decisions

1. ML-DSA certificates are an experimental opt-in for internal clients, not a default (option A).
2. ML-DSA client certificates for mTLS are in scope (option C).
3. Only SelfSigned/CA issuers; no ACME.
4. Default parameter set is 65, set explicitly.
5. The backend validates `keyAlgorithm` against RSA/ECDSA/MLDSA.
6. The backend moves to Go 1.27.
7. cert-manager readiness isn't detected; its rejection is surfaced as a failed certificate plus help text.
8. Version check on managed certificates only; issuers get a warning.
9. Classical leaf under an ML-DSA CA on EG 1.7–1.9 is unsupported, not blocked.
10. mTLS ML-DSA acceptance is a switch (`mtls.acceptMLDSAClientCertificates`) that renders a fixed list, not a free-text field and not always on.
11. The switch and a custom `signatureAlgorithms` can't both be set.
12. Ships in v0.8.0 with the ECDH curves work (v0.7.0 was cut before it).
