package models

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestActiveHealthCheck_NewOptionsValidation(t *testing.T) {
	str := func(s string) *string { return &s }
	httpCheck := func(protocol string) ActiveHealthCheckConfig {
		return ActiveHealthCheckConfig{Type: "HTTP", HTTP: &HTTPActiveHealthCheckConfig{Path: "/healthz", Protocol: str(protocol)}}
	}
	grpcCheck := func(hostname string) ActiveHealthCheckConfig {
		return ActiveHealthCheckConfig{Type: "GRPC", GRPC: &GRPCActiveHealthCheckConfig{Hostname: str(hostname)}}
	}
	disable := true

	for _, tc := range []struct {
		name    string
		config  ActiveHealthCheckConfig
		wantErr string
	}{
		{name: "protocol Auto", config: httpCheck("Auto")},
		{name: "protocol HTTP1", config: httpCheck("HTTP1")},
		{name: "protocol HTTP2", config: httpCheck("HTTP2")},
		{name: "protocol HTTP3", config: httpCheck("HTTP3"), wantErr: "protocol must be"},
		{name: "protocol empty", config: httpCheck(""), wantErr: "protocol must be"},
		{
			name:    "protocol on TCP",
			config:  ActiveHealthCheckConfig{Type: "TCP", HTTP: &HTTPActiveHealthCheckConfig{Protocol: str("HTTP2")}},
			wantErr: "http.protocol is only allowed",
		},
		{name: "grpc hostname", config: grpcCheck("grpc.internal")},
		{
			name: "hostname on HTTP",
			config: ActiveHealthCheckConfig{
				Type: "HTTP",
				HTTP: &HTTPActiveHealthCheckConfig{Path: "/healthz"},
				GRPC: &GRPCActiveHealthCheckConfig{Hostname: str("grpc.internal")},
			},
			wantErr: "grpc.hostname is only allowed",
		},
		{name: "hostname too long", config: grpcCheck(strings.Repeat("a.", 126) + "aa"), wantErr: "invalid grpc.hostname"},
		{name: "hostname bad characters", config: grpcCheck("bad_host!"), wantErr: "invalid grpc.hostname"},
		{name: "hostname empty", config: grpcCheck(""), wantErr: "invalid grpc.hostname"},
		{name: "disableConnectionReuse on TCP", config: ActiveHealthCheckConfig{Type: "TCP", DisableConnectionReuse: &disable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.config.Validate()
			if tc.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tc.wantErr)
		})
	}
}
