package domainplan

import (
	"log"
	"slices"

	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
)

// MLDSAClientSignatureAlgorithms is rendered for a domain that accepts ML-DSA
// client certificates. Envoy applies the list both to what it signs with and to
// what it verifies from clients, and its default verify list has no ML-DSA, so
// the classical algorithms are listed too: BoringSSL's default signing order
// without its SHA-1 fallbacks. Leaving one out breaks handshakes for a server
// certificate that needs it.
var MLDSAClientSignatureAlgorithms = []string{
	"mldsa65", "mldsa44", "mldsa87",
	"ed25519",
	"ecdsa_secp256r1_sha256", "rsa_pss_rsae_sha256", "rsa_pkcs1_sha256",
	"ecdsa_secp384r1_sha384", "rsa_pss_rsae_sha384", "rsa_pkcs1_sha384",
	"ecdsa_secp521r1_sha512", "rsa_pss_rsae_sha512", "rsa_pkcs1_sha512",
}

// BuildClientTrafficPolicyConfig builds a ClientTrafficPolicyConfig from domain and settings config
func BuildClientTrafficPolicyConfig(domain *models.Domain, config *models.DomainSettingsConfig, caSecretRefs []kubernetes.SecretRefPolicyConfig) *kubernetes.ClientTrafficPolicyConfig {
	ctpName := domain.K8sGatewayName + "-ctp"
	ctpConfig := &kubernetes.ClientTrafficPolicyConfig{
		Name:      ctpName,
		Namespace: domain.Namespace,
		GatewayID: domain.ID.String(),
		TargetRef: kubernetes.ClientTrafficPolicyTargetRef{
			Group: "gateway.networking.k8s.io",
			Kind:  "Gateway",
			Name:  domain.K8sGatewayName,
		},
	}

	if config.ClientConnection != nil {
		if config.ClientConnection.TCPKeepalive != nil {
			ctpConfig.TCPKeepalive = &kubernetes.TCPKeepalivePolicyConfig{
				Probes:   config.ClientConnection.TCPKeepalive.Probes,
				IdleTime: config.ClientConnection.TCPKeepalive.IdleTime,
				Interval: config.ClientConnection.TCPKeepalive.Interval,
			}
		}
		if config.ClientConnection.ProxyProtocol != nil && config.ClientConnection.ProxyProtocol.Enabled {
			ctpConfig.EnableProxyProtocol = true
		}
		if config.ClientConnection.ConnectionLimit != nil || config.ClientConnection.BufferLimit != nil {
			ctpConfig.Connection = &kubernetes.ConnectionPolicyConfig{}
			if config.ClientConnection.BufferLimit != nil {
				ctpConfig.Connection.BufferLimit = config.ClientConnection.BufferLimit
			}
			if config.ClientConnection.ConnectionLimit != nil {
				ctpConfig.Connection.MaxConnections = config.ClientConnection.ConnectionLimit.MaxConnections
				ctpConfig.Connection.CloseDelay = config.ClientConnection.ConnectionLimit.CloseDelay
				ctpConfig.Connection.MaxConnectionDuration = config.ClientConnection.ConnectionLimit.MaxConnectionDuration
				ctpConfig.Connection.MaxRequestsPerConnection = config.ClientConnection.ConnectionLimit.MaxRequestsPerConnection
			}
		}
	}

	if config.Timeout != nil && config.Timeout.HTTP != nil {
		ctpConfig.Timeout = &kubernetes.TimeoutPolicyConfig{
			HTTP: &kubernetes.HTTPTimeoutPolicyConfig{
				RequestReceivedTimeout: config.Timeout.HTTP.RequestReceivedTimeout,
				IdleTimeout:            config.Timeout.HTTP.IdleTimeout,
			},
		}
	}

	if config.HTTP3 != nil && config.HTTP3.Enabled {
		ctpConfig.HTTP3 = &kubernetes.HTTP3PolicyConfig{Enabled: true}
	}

	if config.TLS != nil && !config.TLS.IsEmpty() {
		ctpConfig.TLS = &kubernetes.TLSPolicyConfig{
			MinVersion:          config.TLS.MinVersion,
			MaxVersion:          config.TLS.MaxVersion,
			Ciphers:             config.TLS.Ciphers,
			ECDHCurves:          config.TLS.ECDHCurves,
			SignatureAlgorithms: config.TLS.SignatureAlgorithms,
		}
	}

	// A custom list wins: the write path rejects it together with the flag.
	mldsaList := false
	if config.MTLS != nil && config.MTLS.Enabled && config.MTLS.AcceptMLDSAClientCertificates {
		if ctpConfig.TLS == nil {
			ctpConfig.TLS = &kubernetes.TLSPolicyConfig{}
		}
		if len(ctpConfig.TLS.SignatureAlgorithms) == 0 {
			ctpConfig.TLS.SignatureAlgorithms = slices.Clone(MLDSAClientSignatureAlgorithms)
			mldsaList = true
		}
	}

	if config.ClientIPDetection != nil {
		ctpConfig.ClientIPDetection = &kubernetes.ClientIPDetectionPolicyConfig{}
		if config.ClientIPDetection.XForwardedFor != nil {
			ctpConfig.ClientIPDetection.XForwardedFor = &kubernetes.XForwardedForPolicyConfig{
				NumTrustedHops: config.ClientIPDetection.XForwardedFor.NumTrustedHops,
			}
		}
		if config.ClientIPDetection.CustomHeader != nil {
			ctpConfig.ClientIPDetection.CustomHeader = &kubernetes.CustomHeaderPolicyConfig{
				Name:       config.ClientIPDetection.CustomHeader.Name,
				FailClosed: config.ClientIPDetection.CustomHeader.FailClosed,
			}
		}
	}

	// mTLS client validation.
	//
	// Deliberately NOT gated on len(caSecretRefs) > 0. Before Phase 2G it
	// was, which meant an mTLS-enabled domain whose CA refs came back empty
	// rendered byte-identically to a domain with no security settings at
	// all -- silently unauthenticated, Gateway-wide. Emitting the block with
	// an empty ref list makes Envoy reject instead.
	if config.MTLS != nil && config.MTLS.Enabled {
		// Backstop for configs saved before optional+matchers was rejected:
		// matchers require a client certificate, so render it as required.
		optional := config.MTLS.Optional && len(config.MTLS.SANWhitelist) == 0 && len(config.MTLS.HashWhitelist) == 0
		if config.MTLS.Optional && !optional {
			log.Printf("Warning: domain %s: optional mTLS cannot be combined with SAN or certificate-hash matching; rendering client certificate as required", domain.ID)
		}
		ctpConfig.ClientValidation = &kubernetes.ClientValidationPolicyConfig{
			Optional:          optional,
			CACertificateRefs: caSecretRefs,
		}
		for _, san := range config.MTLS.SANWhitelist {
			ctpConfig.ClientValidation.SANMatchers = append(ctpConfig.ClientValidation.SANMatchers, kubernetes.SANMatcherPolicyConfig{
				Type:  san.Type,
				Match: san.Value,
			})
		}
		ctpConfig.ClientValidation.CertificateHashes = config.MTLS.HashWhitelist
		certDetails := []string{"Subject", "Cert", "DNS", "URI"}
		// A URL-encoded ML-DSA certificate (~8 KB) exceeds common 8 KB header
		// limits, so only its Hash (which Envoy always adds) identifies it.
		if mldsaList {
			certDetails = []string{"Subject", "DNS", "URI"}
		}
		ctpConfig.Headers = &kubernetes.HeadersPolicyConfig{
			XForwardedClientCert: &kubernetes.XFCCPolicyConfig{
				Mode:             "AppendForward",
				CertDetailsToAdd: certDetails,
			},
		}
	}

	// Set after the mTLS block so it joins XFCC instead of replacing it.
	if !config.Headers.IsEmpty() {
		if ctpConfig.Headers == nil {
			ctpConfig.Headers = &kubernetes.HeadersPolicyConfig{}
		}
		ctpConfig.Headers.DisableRetryAfterHeader = true
	}

	return ctpConfig
}
