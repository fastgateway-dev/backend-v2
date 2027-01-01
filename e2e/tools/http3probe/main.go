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
	Error     string `json:"error"`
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

	var res result
	if negotiated, err := probe(*addr, *sni, id, *timeout); err != nil {
		res.Error = err.Error()
	} else {
		res.Connected, res.Curve = true, negotiated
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

// probe returns the curve the handshake negotiated.
func probe(addr, sni string, id tls.CurveID, timeout time.Duration) (string, error) {

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	conn, err := quic.DialAddr(ctx, addr, &tls.Config{
		InsecureSkipVerify: true, // only the key exchange is under test
		ServerName:         sni,
		NextProtos:         []string{"h3"},
		CurvePreferences:   []tls.CurveID{id},
	}, &quic.Config{HandshakeIdleTimeout: timeout})
	if err != nil {
		return "", err
	}
	negotiated := conn.ConnectionState().TLS.CurveID
	_ = conn.CloseWithError(0, "")
	return negotiated.String(), nil
}
