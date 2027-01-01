package certdist

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseNotAfter_MLDSA(t *testing.T) {
	notAfter := time.Now().Add(24 * time.Hour).Truncate(time.Second)

	got := parseNotAfter(generateTestMLDSACAPEM(t, notAfter))

	require.NotNil(t, got)
	assert.True(t, notAfter.Equal(*got), "expected %v, got %v", notAfter, *got)
}

// generateTestMLDSACAPEM builds a self-signed ML-DSA-65 CA certificate.
func generateTestMLDSACAPEM(t *testing.T, notAfter time.Time) []byte {
	t.Helper()

	priv, err := mldsa.GenerateKey(mldsa.MLDSA65())
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "mldsa-test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
