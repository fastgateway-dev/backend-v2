// Command http3probe makes one HTTP/3 (QUIC) handshake offering a single TLS
// curve and prints one JSON line saying what happened. It exits 0 whether or
// not it connected: the caller decides what the outcome means. Bad arguments
// exit 2 with the error on stderr.
//
// It is its own module so that quic-go stays out of the backend's go.mod.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/quic-go/quic-go"
)

type result struct {
	Connected bool   `json:"connected"`
	Curve     string `json:"curve"`
	// LeafKeyAlgorithm is the public key algorithm of the certificate the
	// server presented, e.g. "RSA" or "ML-DSA". The certificate is not verified.
	LeafKeyAlgorithm string `json:"leafKeyAlgorithm"`
	Error            string `json:"error"`
}

func main() {
	addr := flag.String("addr", "", "gateway ip:port")
	sni := flag.String("sni", "", "TLS server name")
	curve := flag.String("curve", "", "the only curve to offer: X25519MLKEM768 or X25519")
	timeout := flag.Duration("timeout", 10*time.Second, "handshake timeout")
	flag.Parse() // exits 2 on a parse error

	curves := map[string]tls.CurveID{
		"X25519MLKEM768": tls.X25519MLKEM768,
		"X25519":         tls.X25519,
	}
	id, ok := curves[*curve]
	switch {
	case *addr == "":
		usageError("-addr is required")
	case *sni == "":
		usageError("-sni is required")
	case !ok:
		usageError(fmt.Sprintf("unknown curve %q", *curve))
	}

	res, err := probe(*addr, *sni, id, *timeout)
	if err != nil {
		res = result{Error: err.Error()}
	}
	if err := json.NewEncoder(os.Stdout).Encode(res); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func usageError(msg string) {
	fmt.Fprintln(os.Stderr, "http3probe: "+msg)
	os.Exit(2)
}

// probe returns what the handshake negotiated.
func probe(addr, sni string, id tls.CurveID, timeout time.Duration) (result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	conn, err := quic.DialAddr(ctx, addr, &tls.Config{
		InsecureSkipVerify: true, // trust is not under test
		ServerName:         sni,
		NextProtos:         []string{"h3"},
		CurvePreferences:   []tls.CurveID{id},
	}, &quic.Config{HandshakeIdleTimeout: timeout})
	if err != nil {
		return result{}, err
	}
	state := conn.ConnectionState().TLS
	res := result{Connected: true, Curve: state.CurveID.String()}
	if len(state.PeerCertificates) > 0 {
		res.LeafKeyAlgorithm = state.PeerCertificates[0].PublicKeyAlgorithm.String()
	}
	_ = conn.CloseWithError(0, "")
	return res, nil
}
