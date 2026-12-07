//go:build !go1.27

package jwt_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/jwt"
)

// Built with Go 1.26, ML-DSA fails at construction with a message that says
// why, rather than as an unknown algorithm.
func TestMLDSANeedsGo127(t *testing.T) {
	t.Parallel()

	_, err := jwt.GenerateKey(jwt.KeyTypeMLDSA65, 0)
	require.ErrorContains(t, err, "Go 1.27")

	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	_, err = jwt.NewKeySigner(jwt.MLDSA65, edKey)
	require.ErrorContains(t, err, "Go 1.27")
}
