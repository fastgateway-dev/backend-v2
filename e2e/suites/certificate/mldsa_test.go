//go:build e2e && certe2e

package certificate

import (
	"bufio"
	"context"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/kubernetes"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// ML-DSA certificates, end to end. Issuance needs cert-manager's
// MLDSAPrivateKeys feature gate and serving needs Envoy Gateway 1.10; both are
// set up by .github/workflows/e2e-certificate.yml.
//
// None of these tests call t.Parallel(): they change the shared domain's
// certificate and settings.

const (
	mldsaGateMessage = "ML-DSA certificates requires Envoy Gateway 1.10 or later"

	// certificateRequiredAlert is how crypto/tls reports a server that wanted
	// a client certificate and got none.
	certificateRequiredAlert = "remote error: tls: certificate required"

	gatewayAttemptTimeout = 10 * time.Second

	// http3ProbeTimeout bounds each HTTP/3 polling phase.
	http3ProbeTimeout = 90 * time.Second
)

// TestMLDSACertificateRejectedBelowEG110 proves the control plane refuses an
// ML-DSA certificate for a cluster that cannot serve it.
func TestMLDSACertificateRejectedBelowEG110(t *testing.T) {
	if harness.EG110Supported(env.Cfg.EnvoyGatewayVersion) {
		t.Skipf("Envoy Gateway %q supports ML-DSA certificates — skipping", env.Cfg.EnvoyGatewayVersion)
	}
	ctx, cancel := context.WithTimeout(context.Background(), issuerReadyTimeout+time.Minute)
	defer cancel()

	// The gate is checked after the issuer grant, so the request needs a
	// real, granted issuer to reach it. Its own key type does not matter.
	issuerID := createGrantedCAIssuer(t, ctx, "e2e gate CA", "ECDSA", 256)

	certID, _, err := env.Admin.CreateCertificate(ctx, env.ProjectID, map[string]any{
		"name":         harness.UniqueName(t),
		"issuerId":     issuerID,
		"usage":        "server",
		"keyMode":      "managed",
		"dnsNames":     []string{env.Cfg.GatewayDomain},
		"keyAlgorithm": "MLDSA",
		"keySize":      65,
	})
	if err == nil {
		cleanupCertificate(t, certID)
		t.Fatalf("ML-DSA certificate %s was accepted on Envoy Gateway %q, want 400 %q",
			certID, env.Cfg.EnvoyGatewayVersion, mldsaGateMessage)
	}
	var statusErr *harness.StatusError
	if !errors.As(err, &statusErr) {
		t.Fatalf("create ML-DSA certificate: %v, want 400 %q", err, mldsaGateMessage)
	}
	if statusErr.StatusCode != http.StatusBadRequest || !strings.Contains(statusErr.Body, mldsaGateMessage) {
		t.Fatalf("create ML-DSA certificate on Envoy Gateway %q: status %d body %s, want 400 %q",
			env.Cfg.EnvoyGatewayVersion, statusErr.StatusCode, statusErr.Body, mldsaGateMessage)
	}
}

// TestMLDSAServerCertificate proves the gateway serves an ML-DSA-65 leaf that
// chains to its ML-DSA-65 CA.
func TestMLDSAServerCertificate(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	ctx, cancel := context.WithTimeout(context.Background(),
		issuerReadyTimeout+certReadyTimeout+leafSecretTimeout+gatewayServingTimeout+2*time.Minute)
	defer cancel()

	certID, roots := issueMLDSAServerCert(t, ctx)
	attachServerCert(t, ctx, certID)
	leaf := waitForMLDSALeaf(t, ctx, roots)

	requireMLDSA65(t, "served leaf", leaf)
	if !slices.Contains(leaf.DNSNames, env.Cfg.GatewayDomain) {
		t.Fatalf("served leaf DNSNames = %v, want %s", leaf.DNSNames, env.Cfg.GatewayDomain)
	}
}

// TestMLDSAClientCertificateMTLS proves acceptMLDSAClientCertificates decides
// whether the gateway accepts an ML-DSA-65 client certificate.
//
// Domain mTLS is strict (not optional): under optional mTLS a request whose
// certificate was never sent also gets 200, which would make every assertion
// here meaningless. The trust bundle, the certificates and the route are the
// same in both phases; only the flag changes. An ECDSA client certificate from
// a second trusted CA must get 200 in both, which shows that a rejected ML-DSA
// certificate is not an outage or a broken trust bundle.
func TestMLDSAClientCertificateMTLS(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	cleanupClientMTLSDomainSettings(t, false)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()

	// Distinct CA common names: both CAs are in one trust bundle.
	mldsaCA := createGrantedCAIssuer(t, ctx, "e2e ML-DSA client CA", "MLDSA", 65)
	ecdsaCA := createGrantedCAIssuer(t, ctx, "e2e ECDSA client CA", "ECDSA", 256)
	mldsaCert, mldsaCAPEM := issueClientCert(t, ctx, mldsaCA, "MLDSA", 65)
	ecdsaCert, ecdsaCAPEM := issueClientCert(t, ctx, ecdsaCA, "ECDSA", 256)
	requireMLDSA65(t, "ML-DSA client certificate", mldsaCert.Leaf)
	if got := ecdsaCert.Leaf.PublicKeyAlgorithm; got != x509.ECDSA {
		t.Fatalf("classical client certificate key = %s, want ECDSA", got)
	}

	// The route goes up before mTLS: the fixture's own probes carry no
	// client certificate.
	teamID := mldsaTeamID(t)
	name, path := clientMTLSUniquePath(t)
	harness.NewFixture(t, env).Route(services.CreateRouteInput{
		Name:   name,
		TeamID: teamID,
		Config: models.RouteConfig{
			RouteType: models.RouteTypeBackend,
			Matches: []models.RouteMatch{
				{Path: &models.PathMatch{Type: "Prefix", Value: path}},
			},
			Backends: []models.RouteBackend{
				{Type: models.BackendTypeKubernetes, Namespace: clientMTLSBackendNamespace, Service: clientMTLSNginxService, Port: clientMTLSNginxPort, Weight: 100},
			},
			URLRewrite: clientMTLSRewriteTo("/"),
		},
	})

	t.Cleanup(func() { cleanupClientMTLSDomainSettings(t, true) })
	if _, err := updateClientMTLSDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		MTLS: &models.DomainMTLSConfig{Enabled: true},
	}); err != nil {
		t.Fatalf("enable strict domain mTLS: %v", err)
	}
	// ECDSA CA last: its 200 below then shows that both CAs have arrived.
	if _, err := addClientMTLSDomainCA(ctx, env.ProjectID, env.DomainID, "ML-DSA client CA", mldsaCAPEM); err != nil {
		t.Fatalf("add ML-DSA CA to domain mTLS: %v", err)
	}
	if _, err := addClientMTLSDomainCA(ctx, env.ProjectID, env.DomainID, "ECDSA client CA", ecdsaCAPEM); err != nil {
		t.Fatalf("add ECDSA CA to domain mTLS: %v", err)
	}
	waitForDomainCTPAccepted(t, ctx)

	accepted := func(what string, cert *tls.Certificate, wantMLDSAOffered bool) {
		t.Helper()
		pollUntil(t, ctx, clientMTLSRouteLiveTimeout, what+" getting 200", func() (bool, error) {
			res, err := requestWithClientCert(ctx, path, cert)
			if err != nil {
				return false, fmt.Errorf("%w (server asked for %v, certificate sent: %t)", err, res.schemes, res.sent)
			}
			// sent guards against a 200 from a listener that does not ask
			// for a certificate yet.
			if res.status != http.StatusOK || !res.sent || slices.Contains(res.schemes, tls.MLDSA65) != wantMLDSAOffered {
				return false, fmt.Errorf("status %d, certificate sent: %t, server asked for %v (want MLDSA65 offered: %t)",
					res.status, res.sent, res.schemes, wantMLDSAOffered)
			}
			return true, nil
		})
	}
	// rejected wants the server to ask for a certificate, without offering
	// ML-DSA, and to refuse the connection because none arrived.
	rejected := func(what string, cert *tls.Certificate) {
		t.Helper()
		pollUntil(t, ctx, clientMTLSRouteLiveTimeout, what+" being refused", func() (bool, error) {
			res, err := requestWithClientCert(ctx, path, cert)
			if err == nil {
				return false, fmt.Errorf("got status %d, want %q", res.status, certificateRequiredAlert)
			}
			if !strings.Contains(err.Error(), certificateRequiredAlert) {
				return false, fmt.Errorf("want %q: %w", certificateRequiredAlert, err)
			}
			if !res.requested || res.sent || slices.Contains(res.schemes, tls.MLDSA65) {
				return false, fmt.Errorf("certificate requested: %t, sent: %t, server asked for %v (want no MLDSA65)",
					res.requested, res.sent, res.schemes)
			}
			return true, nil
		})
	}

	// Flag off.
	accepted("flag off: ECDSA client certificate", &ecdsaCert, false)
	rejected("flag off: no client certificate", nil)
	rejected("flag off: ML-DSA client certificate", &mldsaCert)

	// Flag on. The CA list is part of the MTLS block, so send the stored one back.
	settings, err := getClientMTLSDomainSettings(ctx, env.ProjectID, env.DomainID)
	if err != nil {
		t.Fatalf("read domain settings: %v", err)
	}
	if settings.MTLS == nil || len(settings.MTLS.CACerts) != 2 {
		t.Fatalf("domain mTLS settings = %+v, want 2 CA certificates", settings.MTLS)
	}
	settings.MTLS.AcceptMLDSAClientCertificates = true
	if _, err := updateClientMTLSDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		MTLS: settings.MTLS,
	}); err != nil {
		t.Fatalf("turn on acceptMLDSAClientCertificates: %v", err)
	}
	waitForDomainCTPAccepted(t, ctx)

	accepted("flag on: ML-DSA client certificate", &mldsaCert, true)
	accepted("flag on: ECDSA client certificate", &ecdsaCert, true)
}

// TestMLDSAServerCertificateHTTP3 records whether the gateway serves an ML-DSA
// certificate over HTTP/3. It is a measurement: it passes either way and logs
// an HTTP3_MLDSA_RESULT line, failing only when the setup breaks. It first
// connects over HTTP/3 with the domain's RSA certificate, so that an
// unreachable QUIC listener is reported as inconclusive and not as a verdict
// on ML-DSA.
func TestMLDSAServerCertificateHTTP3(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)
	cleanupClientMTLSDomainSettings(t, false)

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	probeBin := buildHTTP3Probe(t, ctx)
	certID, roots := issueMLDSAServerCert(t, ctx)

	// Back to the domain's own (RSA) secret for the control probe.
	if err := detachServerCert(ctx); err != nil {
		t.Fatalf("detach the domain's certificate: %v", err)
	}
	t.Cleanup(func() { cleanupClientMTLSDomainSettings(t, true) })
	if _, err := updateClientMTLSDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		HTTP3: &models.HTTP3Config{Enabled: true},
	}); err != nil {
		t.Fatalf("enable HTTP/3: %v", err)
	}
	waitForDomainCTPAccepted(t, ctx)
	control := pollHTTP3Probe(t, ctx, probeBin, "RSA")
	controlOK := control.Connected && control.LeafKeyAlgorithm == "RSA"

	attachServerCert(t, ctx, certID)
	// TCP serving the leaf shows that the certificate reached Envoy.
	waitForMLDSALeaf(t, ctx, roots)
	res := pollHTTP3Probe(t, ctx, probeBin, x509.MLDSA.String())

	leaf := res.LeafKeyAlgorithm
	if leaf == "" {
		leaf = "none"
	}
	line := fmt.Sprintf("HTTP3_MLDSA_RESULT connected=%t leaf=%s", res.Connected, leaf)
	if !controlOK {
		t.Logf("control probe: connected=%t leaf=%q error=%s", control.Connected, control.LeafKeyAlgorithm, control.Error)
		// A connection with the ML-DSA certificate stands on its own.
		if !res.Connected {
			line += " (inconclusive: HTTP/3 did not connect with the RSA certificate either)"
		}
	}
	if !res.Connected {
		t.Logf("probe error: %s", res.Error)
	}
	recordStepSummary(t, line)
}

// --- certificate helpers ---

// createGrantedCAIssuer creates a self-signed CA issuer with the given key,
// grants it to the project, and deletes it when t ends.
func createGrantedCAIssuer(t *testing.T, ctx context.Context, commonName, keyAlgorithm string, keySize int) string {
	t.Helper()
	issuerID := createSelfSignedCAIssuerWithKey(t, ctx, harness.UniqueName(t), commonName, keyAlgorithm, keySize, func(id string) {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := env.Admin.Do(ctx, http.MethodDelete, "/certificates/issuers/"+id, nil, nil); err != nil {
				t.Errorf("cleanup: delete issuer %s: %v", id, err)
			}
		})
	})
	if err := env.Admin.GrantIssuer(ctx, issuerID, env.ProjectID); err != nil {
		t.Fatalf("grant issuer %s to project %s: %v", issuerID, env.ProjectID, err)
	}
	return issuerID
}

// cleanupCertificate deletes certID when t ends. It must be detached from any
// domain by then.
func cleanupCertificate(t *testing.T, certID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		path := "/projects/" + env.ProjectID + "/certificates/" + certID
		if _, err := env.Admin.Do(ctx, http.MethodDelete, path, nil, nil); err != nil {
			t.Errorf("cleanup: delete certificate %s: %v", certID, err)
		}
	})
}

// createReadyCertificate creates a managed certificate from body, approves it
// if the project asks for that, and waits until it is issued.
func createReadyCertificate(t *testing.T, ctx context.Context, body map[string]any) string {
	t.Helper()
	certID, approvalID, err := env.Admin.CreateCertificate(ctx, env.ProjectID, body)
	if err != nil {
		t.Fatalf("create certificate %v: %v", body["name"], err)
	}
	if certID == "" {
		t.Fatalf("create certificate %v: response had no certificate id", body["name"])
	}
	cleanupCertificate(t, certID)
	if approvalID != "" {
		if err := env.Approver.ApproveAllStages(ctx, env.ProjectID, certID); err != nil {
			t.Fatalf("approve certificate %s: %v", certID, err)
		}
	}
	pollUntil(t, ctx, certReadyTimeout, fmt.Sprintf("certificate %s becoming ready", certID), func() (bool, error) {
		status, err := env.Admin.CertificateStatus(ctx, env.ProjectID, certID)
		if err != nil {
			return false, err
		}
		switch status {
		case "ready":
			return true, nil
		case "error":
			t.Fatalf("certificate %s entered error status", certID)
		}
		return false, fmt.Errorf("status %q", status)
	})
	return certID
}

// issueMLDSAServerCert issues an ML-DSA-65 server certificate for the gateway
// domain from its own ML-DSA-65 CA, and returns the pool holding only that CA.
func issueMLDSAServerCert(t *testing.T, ctx context.Context) (certID string, roots *x509.CertPool) {
	t.Helper()
	issuerID := createGrantedCAIssuer(t, ctx, "e2e ML-DSA server CA", "MLDSA", 65)
	certID = createReadyCertificate(t, ctx, map[string]any{
		"name":         harness.UniqueName(t),
		"issuerId":     issuerID,
		"usage":        "server",
		"keyMode":      "managed",
		"dnsNames":     []string{env.Cfg.GatewayDomain},
		"keyAlgorithm": "MLDSA",
		"keySize":      65,
	})
	pollUntil(t, ctx, leafSecretTimeout, fmt.Sprintf("leaf secret for certificate %s existing", certID), func() (bool, error) {
		_, err := env.Kube.ReadSecretKey(ctx, env.Cfg.Namespace, "cert-"+certID, "tls.crt")
		return err == nil, err
	})

	caPEM, err := env.Kube.ReadSecretKey(ctx, env.Cfg.Namespace, "ca-"+issuerID, "ca.crt")
	if err != nil {
		t.Fatalf("read CA secret for issuer %s: %v", issuerID, err)
	}
	block, _ := pem.Decode(caPEM)
	if block == nil {
		t.Fatalf("issuer %s CA secret holds no PEM block", issuerID)
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse CA certificate of issuer %s: %v", issuerID, err)
	}
	requireMLDSA65(t, "server CA", ca)
	roots = x509.NewCertPool()
	roots.AddCert(ca)
	return certID, roots
}

// issueClientCert issues a client certificate from issuerID, exports it, and
// returns it with its CA's PEM.
func issueClientCert(t *testing.T, ctx context.Context, issuerID, keyAlgorithm string, keySize int) (tls.Certificate, string) {
	t.Helper()
	certID := createReadyCertificate(t, ctx, map[string]any{
		"name":         harness.UniqueName(t),
		"issuerId":     issuerID,
		"usage":        "client",
		"keyMode":      "managed",
		"subject":      "e2e-client-" + strings.ToLower(keyAlgorithm),
		"uriSans":      []string{"spiffe://fastgateway/client/e2e-" + strings.ToLower(keyAlgorithm)},
		"keyAlgorithm": keyAlgorithm,
		"keySize":      keySize,
	})
	approvalID, err := env.Admin.RequestExport(ctx, env.ProjectID, certID)
	if err != nil {
		t.Fatalf("request export of certificate %s: %v", certID, err)
	}
	if approvalID != "" {
		if err := env.Approver.ApproveAllStages(ctx, env.ProjectID, certID); err != nil {
			t.Fatalf("approve export of certificate %s: %v", certID, err)
		}
	}
	bundle, err := env.Admin.DownloadExport(ctx, env.ProjectID, certID)
	if err != nil {
		t.Fatalf("download export of certificate %s: %v", certID, err)
	}
	leafPEM, keyPEM, caPEM := splitClientExportBundle(t, bundle)
	cert, err := tls.X509KeyPair([]byte(leafPEM), []byte(keyPEM))
	if err != nil {
		t.Fatalf("load exported %s client certificate %s: %v", keyAlgorithm, certID, err)
	}
	return cert, caPEM
}

// requireMLDSA65 fails t unless cert has an ML-DSA-65 key and was signed with
// ML-DSA-65.
func requireMLDSA65(t *testing.T, what string, cert *x509.Certificate) {
	t.Helper()
	pub, ok := cert.PublicKey.(*mldsa.PublicKey)
	if !ok || pub.Parameters() != mldsa.MLDSA65() {
		t.Fatalf("%s has a %s key (%T), want ML-DSA-65", what, cert.PublicKeyAlgorithm, cert.PublicKey)
	}
	if cert.SignatureAlgorithm != x509.MLDSA65 {
		t.Fatalf("%s is signed with %s, want ML-DSA-65", what, cert.SignatureAlgorithm)
	}
}

// --- domain helpers ---

func detachServerCert(ctx context.Context) error {
	path := "/projects/" + env.ProjectID + "/domains/" + env.DomainID + "/certificate"
	_, err := env.Admin.Do(ctx, http.MethodDelete, path, nil, nil)
	return err
}

// attachServerCert attaches certID to the domain and detaches it when t ends.
func attachServerCert(t *testing.T, ctx context.Context, certID string) {
	t.Helper()
	// Registered first: a failed attach can still leave the domain pointing
	// at the certificate.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := detachServerCert(ctx); err != nil {
			t.Errorf("cleanup: detach certificate %s from domain: %v", certID, err)
		}
	})
	if err := env.Admin.AttachServerCertToDomain(ctx, env.ProjectID, env.DomainID, certID); err != nil {
		t.Fatalf("attach certificate %s to domain %s: %v", certID, env.DomainID, err)
	}
}

// waitForDomainCTPAccepted waits for Envoy Gateway to accept the domain's
// ClientTrafficPolicy, so a rejected one fails with its reason.
func waitForDomainCTPAccepted(t *testing.T, ctx context.Context) {
	t.Helper()
	domain, err := env.Admin.GetDomainByName(ctx, env.ProjectID, env.Cfg.DomainName)
	if err != nil {
		t.Fatalf("resolve domain %q: %v", env.Cfg.DomainName, err)
	}
	if err := harness.WaitForNamedPolicyAccepted(ctx, env.Kube, kubernetes.ClientTrafficPolicyGVR, domain.Namespace, domain.K8sGatewayName+"-ctp", time.Minute); err != nil {
		t.Fatal(err)
	}
}

func mldsaTeamID(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(env.TeamID)
	if err != nil {
		t.Fatalf("parse team ID %q: %v", env.TeamID, err)
	}
	return id
}

// --- data-plane helpers ---

func gatewayHostPort() string {
	return net.JoinHostPort(env.Cfg.GatewayIP, strconv.Itoa(env.Cfg.GatewayPort))
}

// waitForMLDSALeaf polls a verifying TLS 1.3 handshake that trusts only roots
// until the gateway serves an ML-DSA leaf, and returns it. crypto/tls offers
// ML-DSA by default in TLS 1.3, so nothing has to be opted into.
func waitForMLDSALeaf(t *testing.T, ctx context.Context, roots *x509.CertPool) (leaf *x509.Certificate) {
	t.Helper()
	pollUntil(t, ctx, gatewayServingTimeout, "gateway serving the ML-DSA certificate", func() (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, gatewayAttemptTimeout)
		defer cancel()
		dialer := &tls.Dialer{Config: &tls.Config{
			RootCAs:    roots,
			ServerName: env.Cfg.GatewayDomain,
			MinVersion: tls.VersionTLS13,
		}}
		conn, err := dialer.DialContext(ctx, "tcp", gatewayHostPort())
		if err != nil {
			return false, err
		}
		defer conn.Close()
		leaf = conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
		if leaf.PublicKeyAlgorithm != x509.MLDSA {
			return false, fmt.Errorf("served leaf has a %s key, want ML-DSA", leaf.PublicKeyAlgorithm)
		}
		return true, nil
	})
	return leaf
}

type clientAuthResult struct {
	status    int
	requested bool                  // the server asked for a client certificate
	sent      bool                  // and got one
	schemes   []tls.SignatureScheme // signature schemes the server asked with
}

// requestWithClientCert makes one GET over TLS 1.3. Like crypto/tls with
// Config.Certificates, it sends cert (which may be nil) only if the server's
// certificate request allows it, and it records that request. It uses the
// connection directly because net/http can hide the server's alert behind a
// write error.
func requestWithClientCert(ctx context.Context, path string, cert *tls.Certificate) (res clientAuthResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, gatewayAttemptTimeout)
	defer cancel()

	dialer := &tls.Dialer{Config: &tls.Config{
		InsecureSkipVerify: true, // server trust is not under test
		ServerName:         env.Cfg.GatewayDomain,
		MinVersion:         tls.VersionTLS13,
		GetClientCertificate: func(cri *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			res.requested = true
			res.schemes = slices.Clone(cri.SignatureSchemes)
			if cert == nil || cri.SupportsCertificate(cert) != nil {
				return &tls.Certificate{}, nil
			}
			res.sent = true
			return cert, nil
		},
	}}
	conn, err := dialer.DialContext(ctx, "tcp", gatewayHostPort())
	if err != nil {
		return res, fmt.Errorf("handshake: %w", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return res, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+env.Cfg.GatewayDomain+path, nil)
	if err != nil {
		return res, err
	}
	type reply struct {
		resp *http.Response
		err  error
	}
	replies := make(chan reply, 1)
	go func() {
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		replies <- reply{resp, err}
	}()

	// In TLS 1.3 the server refuses a client certificate after the client's
	// handshake has finished. Give that alert time to arrive before writing.
	var got reply
	select {
	case got = <-replies:
	case <-time.After(time.Second):
		writeErr := req.Write(conn)
		got = <-replies
		if got.err != nil && writeErr != nil {
			got.err = fmt.Errorf("%w (write: %v)", got.err, writeErr)
		}
	}
	if got.err != nil {
		return res, got.err
	}
	defer got.resp.Body.Close()
	res.status = got.resp.StatusCode
	return res, nil
}

// --- HTTP/3 helpers ---

// http3ProbeResult is the JSON line e2e/tools/http3probe prints.
type http3ProbeResult struct {
	Connected        bool   `json:"connected"`
	LeafKeyAlgorithm string `json:"leafKeyAlgorithm"`
	Error            string `json:"error"`
}

// buildHTTP3Probe builds e2e/tools/http3probe, a separate module.
func buildHTTP3Probe(t *testing.T, ctx context.Context) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("http3 probe: can't locate the test file")
	}
	bin := filepath.Join(t.TempDir(), "http3probe")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", bin, ".")
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..", "tools", "http3probe")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("http3 probe: build in %s: %v\n%s", cmd.Dir, err, out)
	}
	return bin
}

// pollHTTP3Probe probes until the gateway answers over HTTP/3 with a leaf of
// wantLeaf's key algorithm or http3ProbeTimeout passes, and returns the last
// result.
func pollHTTP3Probe(t *testing.T, ctx context.Context, probeBin, wantLeaf string) http3ProbeResult {
	t.Helper()
	deadline := time.Now().Add(http3ProbeTimeout)
	for {
		res := runHTTP3Probe(t, ctx, probeBin)
		if (res.Connected && res.LeafKeyAlgorithm == wantLeaf) || time.Now().After(deadline) {
			return res
		}
		select {
		case <-ctx.Done():
			t.Fatalf("http3 probe: %v", ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func runHTTP3Probe(t *testing.T, ctx context.Context, probeBin string) http3ProbeResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// X25519 keeps the key exchange out of the question being asked.
	out, err := exec.CommandContext(ctx, probeBin,
		"-addr", gatewayHostPort(),
		"-sni", env.Cfg.GatewayDomain,
		"-curve", "X25519",
		"-timeout", "10s",
	).Output()
	if err != nil {
		var stderr []byte
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr = exitErr.Stderr
		}
		t.Fatalf("http3 probe: run: %v (stdout: %s, stderr: %s)", err, out, stderr)
	}
	var res http3ProbeResult
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("http3 probe: parse output %q: %v", out, err)
	}
	return res
}

// recordStepSummary logs line and adds it to the GitHub job summary.
func recordStepSummary(t *testing.T, line string) {
	t.Helper()
	t.Log(line)
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Logf("open step summary: %v", err)
		return
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, line); err != nil {
		t.Logf("write step summary: %v", err)
	}
}
