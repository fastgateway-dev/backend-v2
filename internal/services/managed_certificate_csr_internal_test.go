package services

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCSRKeySpec(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	mldsaKey := func(params mldsa.Parameters) crypto.Signer {
		key, err := mldsa.GenerateKey(params)
		require.NoError(t, err)
		return key
	}

	for _, tc := range []struct {
		key  crypto.Signer
		alg  string
		size int
	}{
		{mldsaKey(mldsa.MLDSA44()), "MLDSA", 44},
		{mldsaKey(mldsa.MLDSA65()), "MLDSA", 65},
		{mldsaKey(mldsa.MLDSA87()), "MLDSA", 87},
		{ecKey, "ECDSA", 384},
		{rsaKey, "RSA", 3072},
	} {
		der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, tc.key)
		require.NoError(t, err)
		csr := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))

		require.NoError(t, validateCSRPEM(csr), "%s %d", tc.alg, tc.size)
		alg, size, err := csrKeySpec(csr)
		require.NoError(t, err)
		assert.Equal(t, tc.alg, alg)
		assert.Equal(t, tc.size, size)
	}

	_, _, err = csrKeySpec("not a PEM block")
	assert.Error(t, err)
}
