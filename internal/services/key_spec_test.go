package services

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveKeySpec(t *testing.T) {
	tests := []struct {
		alg      string
		size     int
		isCA     bool
		wantAlg  string
		wantSize int
		wantErr  string
	}{
		{alg: "", size: 0, wantAlg: "RSA", wantSize: 2048},
		{alg: "", size: 0, isCA: true, wantAlg: "RSA", wantSize: 4096},
		{alg: "ECDSA", size: 0, wantAlg: "ECDSA", wantSize: 256},
		{alg: "ECDSA", size: 0, isCA: true, wantAlg: "ECDSA", wantSize: 256},
		{alg: "MLDSA", size: 0, wantAlg: "MLDSA", wantSize: 65},
		{alg: "MLDSA", size: 0, isCA: true, wantAlg: "MLDSA", wantSize: 65},
		{alg: "MLDSA", size: 87, isCA: true, wantAlg: "MLDSA", wantSize: 87},
		{alg: "RSA", size: 3072, wantAlg: "RSA", wantSize: 3072},
		{alg: "ECDSA", size: 521, wantAlg: "ECDSA", wantSize: 521},
		{alg: "MLDSA", size: 2048, wantErr: "invalid key size 2048 for MLDSA: use one of 44, 65, 87"},
		{alg: "ECDSA", size: 2048, wantErr: "invalid key size 2048 for ECDSA: use one of 256, 384, 521"},
		{alg: "RSA", size: 1024, wantErr: "invalid key size 1024 for RSA: use one of 2048, 3072, 4096"},
		{alg: "Ed25519", size: 0, wantErr: `unsupported key algorithm "Ed25519": use RSA, ECDSA or MLDSA`},
		{alg: "mldsa", size: 65, wantErr: `unsupported key algorithm "mldsa": use RSA, ECDSA or MLDSA`},
	}
	for _, tt := range tests {
		alg, size, err := resolveKeySpec(tt.alg, tt.size, tt.isCA)
		if tt.wantErr != "" {
			require.EqualError(t, err, tt.wantErr)
			assert.True(t, errors.Is(err, ErrInvalidKeySpec))
			continue
		}
		require.NoError(t, err, "%s/%d", tt.alg, tt.size)
		assert.Equal(t, tt.wantAlg, alg)
		assert.Equal(t, tt.wantSize, size, "%s/%d ca=%v", tt.alg, tt.size, tt.isCA)
	}
}
