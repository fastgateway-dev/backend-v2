//go:build e2e

package domain

import (
	"context"
	"crypto/tls"
	"fmt"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

var pqcOnly = []tls.CurveID{tls.X25519MLKEM768}

// handshakeCurve is one bounded HandshakeCurve attempt.
func handshakeCurve(ctx context.Context, curves []tls.CurveID) (tls.CurveID, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return env.GW.HandshakeCurve(ctx, curves)
}

// waitForPQCHandshake polls until a PQC-only handshake negotiates
// X25519MLKEM768.
func waitForPQCHandshake(t *testing.T, ctx context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, routeLiveTimeout)
	defer cancel()

	for {
		curve, err := handshakeCurve(ctx, pqcOnly)
		if err == nil && curve == tls.X25519MLKEM768 {
			return
		}
		last := fmt.Sprintf("curve %v, error: %v", curve, err)
		select {
		case <-ctx.Done():
			t.Fatalf("PQC-only handshake never negotiated X25519MLKEM768 within %s (last: %s)", routeLiveTimeout, last)
		case <-time.After(2 * time.Second):
		}
	}
}

// waitForPQCRejected polls until, several times in a row, a handshake offering
// baseline succeeds and a PQC-only one right after it fails. The baseline
// proves the gateway is serving, so the failure is about the curve. It can
// succeed before a new policy reaches Envoy, so a PQC success restarts the
// count instead of failing the test. It returns the baseline's curve.
func waitForPQCRejected(t *testing.T, ctx context.Context, baseline []tls.CurveID) tls.CurveID {
	t.Helper()
	const wantInARow = 3
	ctx, cancel := context.WithTimeout(ctx, routeLiveTimeout)
	defer cancel()

	inARow := 0
	var last string
	for {
		curve, err := handshakeCurve(ctx, baseline)
		if err != nil {
			inARow, last = 0, fmt.Sprintf("baseline handshake: %v", err)
		} else if _, pqcErr := handshakeCurve(ctx, pqcOnly); pqcErr == nil {
			inARow, last = 0, "PQC-only handshake succeeded"
		} else {
			inARow++
			last = fmt.Sprintf("PQC-only rejected %d time(s): %v", inARow, pqcErr)
			if inARow == wantInARow {
				t.Logf("got expected PQC-only failure: %v", pqcErr)
				return curve
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("PQC-only handshake not consistently rejected within %s (last: %s)", routeLiveTimeout, last)
		case <-time.After(2 * time.Second):
		}
	}
}

// setECDHCurves saves curves on the shared domain and waits for its
// ClientTrafficPolicy.
func setECDHCurves(t *testing.T, ctx context.Context, curves ...string) {
	t.Helper()
	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })

	if _, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		TLS: &models.TLSSettingsConfig{ECDHCurves: curves},
	}); err != nil {
		t.Fatalf("set ecdhCurves %v: %v", curves, err)
	}
	waitForDomainCTP(t, ctx)
}

// TestECDHCurvesDefault pins which Envoy Gateway versions offer the
// post-quantum group on a domain with no curves set: 1.10 onwards. With no
// settings the domain has no ClientTrafficPolicy to wait for.
func TestECDHCurvesDefault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+time.Minute)
	defer cancel()

	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })

	if harness.EG110Supported(env.Cfg.EnvoyGatewayVersion) {
		waitForPQCHandshake(t, ctx)
		return
	}
	waitForPQCRejected(t, ctx, nil)
}

// TestECDHCurvesExplicitPQC proves listing X25519MLKEM768 enables it on every
// Envoy Gateway version.
func TestECDHCurvesExplicitPQC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+2*time.Minute)
	defer cancel()

	setECDHCurves(t, ctx, "X25519MLKEM768", "X25519", "P-256")
	waitForPQCHandshake(t, ctx)
}

// TestECDHCurvesWithoutPQC proves leaving X25519MLKEM768 out of the list
// turns it off, while the listed curves still work.
func TestECDHCurvesWithoutPQC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), routeLiveTimeout+2*time.Minute)
	defer cancel()

	setECDHCurves(t, ctx, "X25519", "P-256")
	if curve := waitForPQCRejected(t, ctx, []tls.CurveID{tls.X25519}); curve != tls.X25519 {
		t.Fatalf("X25519 handshake negotiated %v, want %v", curve, tls.X25519)
	}
}

// TestECDHCurvesRejectsUnknown proves curve names are case-sensitive and an
// unknown one is a 400.
func TestECDHCurvesRejectsUnknown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })

	_, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
		TLS: &models.TLSSettingsConfig{ECDHCurves: []string{"x25519"}},
	})
	requireBadRequest(t, err, `invalid ecdhCurves entry "x25519"`)
}
