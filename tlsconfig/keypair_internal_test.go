package tlsconfig

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// writeSelfSigned writes a self-signed pair with the given serial number.
func writeSelfSigned(t *testing.T, certFile, keyFile string, serial int64) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "reload"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(certFile,
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	require.NoError(t, os.WriteFile(keyFile,
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))
}

// touch moves both files' mtimes forward, so a rewrite within the same clock
// tick still counts as a change.
func touch(t *testing.T, at time.Time, files ...string) {
	t.Helper()
	for _, f := range files {
		require.NoError(t, os.Chtimes(f, at, at))
	}
}

func TestKeyPairReloadsChangedFiles(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	writeSelfSigned(t, certFile, keyFile, 1)

	pair, err := newKeyPair(certFile, keyFile)
	require.NoError(t, err)
	clock := time.Now()
	pair.now = func() time.Time { return clock }
	require.Equal(t, int64(1), pair.get().Leaf.SerialNumber.Int64())

	writeSelfSigned(t, certFile, keyFile, 2)
	touch(t, time.Now().Add(time.Minute), certFile, keyFile)

	// Within the stat interval the old pair is still served.
	require.Equal(t, int64(1), pair.get().Leaf.SerialNumber.Int64())

	clock = clock.Add(statInterval)
	require.Equal(t, int64(2), pair.get().Leaf.SerialNumber.Int64())
}

func TestKeyPairKeepsServingWhenReloadFails(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	writeSelfSigned(t, certFile, keyFile, 1)

	pair, err := newKeyPair(certFile, keyFile)
	require.NoError(t, err)
	clock := time.Now()
	pair.now = func() time.Time { return clock }

	// A rotation caught halfway: the new certificate is written, the old key
	// is still there.
	otherCert, otherKey := filepath.Join(dir, "c2.pem"), filepath.Join(dir, "k2.pem")
	writeSelfSigned(t, otherCert, otherKey, 2)
	require.NoError(t, os.Rename(otherCert, certFile))
	touch(t, time.Now().Add(time.Minute), certFile)

	clock = clock.Add(statInterval)
	require.Equal(t, int64(1), pair.get().Leaf.SerialNumber.Int64())

	// The rotation completes, and the next check picks it up.
	require.NoError(t, os.Rename(otherKey, keyFile))
	touch(t, time.Now().Add(2*time.Minute), certFile, keyFile)

	clock = clock.Add(statInterval)
	require.Equal(t, int64(2), pair.get().Leaf.SerialNumber.Int64())
}
