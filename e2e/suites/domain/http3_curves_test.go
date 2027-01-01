//go:build e2e

package domain

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/fastgateway-dev/backend-v2/e2e/harness"
	"github.com/fastgateway-dev/backend-v2/internal/models"
	"github.com/fastgateway-dev/backend-v2/internal/services"
)

// http3ProbeResult is the JSON line e2e/tools/http3probe prints.
type http3ProbeResult struct {
	Connected bool   `json:"connected"`
	Curve     string `json:"curve"`
	Error     string `json:"error"`
}

// TestHTTP3CurveProbe records whether a domain's ecdhCurves also applies to
// HTTP/3: Envoy's QUIC code never sets a curve list on the handshake, so it
// may only apply to HTTPS over TCP. It is a measurement, not an assertion: it
// passes either way, logs an HTTP3_CURVE_RESULT line, skips when the gateway
// can't answer the question, and fails only when the setup breaks.
func TestHTTP3CurveProbe(t *testing.T) {
	harness.SkipIfBelowEG110(t, env.Cfg.EnvoyGatewayVersion)

	// Room for each polling phase below to use its whole routeLiveTimeout.
	ctx, cancel := context.WithTimeout(context.Background(), 4*routeLiveTimeout)
	defer cancel()

	probeBin := buildHTTP3Probe(t, ctx)

	cleanupDomainSettings(t, false)
	t.Cleanup(func() { cleanupDomainSettings(t, true) })

	setHTTP3 := func(tlsSettings *models.TLSSettingsConfig) {
		t.Helper()
		if _, err := updateDomainSettings(ctx, env.ProjectID, env.DomainID, services.UpdateDomainSettingsInput{
			HTTP3: &models.HTTP3Config{Enabled: true},
			TLS:   tlsSettings,
		}); err != nil {
			t.Fatalf("http3 probe: enable HTTP/3 with tls %+v: %v", tlsSettings, err)
		}
		waitForDomainCTP(t, ctx)
	}

	// Default curves: HTTP/3 has to negotiate PQC here, or nothing measured
	// after restricting the list would mean anything.
	setHTTP3(nil)
	first := pollHTTP3Default(t, ctx, probeBin)
	if !first.Connected {
		// Tell "no QUIC at all" apart from "QUIC without PQC".
		if classic := runHTTP3Probe(t, ctx, probeBin, "X25519"); classic.Connected {
			skipHTTP3Probe(t, fmt.Sprintf("HTTP/3 is reachable with X25519 but a PQC-only handshake never connected with default curves: %s; docs keep the 'may not apply to HTTP/3' wording", first.Error))
		}
		skipHTTP3Probe(t, fmt.Sprintf("HTTP/3 not reachable through kind: %s; docs keep the 'may not apply to HTTP/3' wording", first.Error))
	}

	setHTTP3(&models.TLSSettingsConfig{ECDHCurves: []string{"X25519", "P-256"}})
	// The policy can be accepted before Envoy has the new list. The TCP
	// listener refusing PQC shows that it arrived.
	waitForPQCRejected(t, ctx, []tls.CurveID{tls.X25519})

	applies, restricted := pollHTTP3Restricted(t, ctx, probeBin)
	recordHTTP3Probe(t, fmt.Sprintf("HTTP3_CURVE_RESULT curve-list-applies=%t default=%s restricted=%t/%s",
		applies, first.Curve, restricted.Connected, restricted.Curve))
	if !restricted.Connected {
		t.Logf("restricted PQC-only probe error: %s", restricted.Error)
	}
}

// pollHTTP3Default repeats the PQC-only probe until it connects or
// routeLiveTimeout passes, and returns the last result.
func pollHTTP3Default(t *testing.T, ctx context.Context, probeBin string) http3ProbeResult {
	t.Helper()
	deadline := time.Now().Add(routeLiveTimeout)
	for {
		res := runHTTP3Probe(t, ctx, probeBin, "X25519MLKEM768")
		if res.Connected || time.Now().After(deadline) {
			return res
		}
		sleepHTTP3Probe(t, ctx)
	}
}

// pollHTTP3Restricted decides whether the restricted curve list reaches QUIC.
// It wants the same answer several times in a row: a PQC-only handshake that
// connects (the list does not apply), or one that fails right after an X25519
// one connects (it does; the X25519 success rules out an outage). It skips t
// when neither settles within routeLiveTimeout.
func pollHTTP3Restricted(t *testing.T, ctx context.Context, probeBin string) (applies bool, pqc http3ProbeResult) {
	t.Helper()
	const wantInARow = 5
	deadline := time.Now().Add(routeLiveTimeout)
	connected, rejected := 0, 0
	var last string
	for {
		pqc = runHTTP3Probe(t, ctx, probeBin, "X25519MLKEM768")
		if pqc.Connected {
			connected, rejected, last = connected+1, 0, "PQC-only connected"
		} else if classic := runHTTP3Probe(t, ctx, probeBin, "X25519"); classic.Connected {
			connected, rejected, last = 0, rejected+1, "PQC-only rejected: "+pqc.Error
		} else {
			connected, rejected, last = 0, 0, "X25519 failed too: "+classic.Error
		}
		if connected == wantInARow {
			return false, pqc
		}
		if rejected == wantInARow {
			return true, pqc
		}
		if time.Now().After(deadline) {
			skipHTTP3Probe(t, fmt.Sprintf("HTTP/3 probe inconclusive after restricting the curves (last: %s); docs keep the 'may not apply to HTTP/3' wording", last))
		}
		sleepHTTP3Probe(t, ctx)
	}
}

func sleepHTTP3Probe(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-ctx.Done():
		t.Fatalf("http3 probe: %v", ctx.Err())
	case <-time.After(2 * time.Second):
	}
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

// runHTTP3Probe runs the probe once, offering only curve.
func runHTTP3Probe(t *testing.T, ctx context.Context, probeBin, curve string) http3ProbeResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, probeBin,
		"-addr", net.JoinHostPort(env.Cfg.GatewayIP, strconv.Itoa(env.Cfg.GatewayPort)),
		"-sni", env.Cfg.GatewayDomain,
		"-curve", curve,
		"-timeout", "10s",
	).Output()
	if err != nil {
		t.Fatalf("http3 probe: run: %v (output: %s)", err, out)
	}
	var res http3ProbeResult
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("http3 probe: parse output %q: %v", out, err)
	}
	return res
}

// skipHTTP3Probe skips t, recording why the question went unanswered.
func skipHTTP3Probe(t *testing.T, reason string) {
	t.Helper()
	recordHTTP3Probe(t, "HTTP3_CURVE_RESULT skipped: "+reason)
	t.SkipNow()
}

// recordHTTP3Probe logs line and adds it to the GitHub job summary, so the
// result is visible without reading the test log.
func recordHTTP3Probe(t *testing.T, line string) {
	t.Helper()
	t.Log(line)
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Logf("http3 probe: open step summary: %v", err)
		return
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, line); err != nil {
		t.Logf("http3 probe: write step summary: %v", err)
	}
}
