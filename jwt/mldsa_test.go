//go:build go1.27

package jwt_test

import (
	"context"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/jwt"
)

func mldsaKey(t *testing.T, params mldsa.Parameters) *mldsa.PrivateKey {
	t.Helper()
	key, err := mldsa.GenerateKey(params)
	require.NoError(t, err)
	return key
}

func accessClaims() jwt.Claims {
	return jwt.Claims{
		Subject:   "user-1",
		Issuer:    "aioz-auth",
		Audience:  []string{"aioz-api"},
		ExpiresAt: time.Now().Add(15 * time.Minute),
	}
}

func TestMLDSASignsAndVerifies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tc := range []struct {
		alg    jwt.Algorithm
		params mldsa.Parameters
		// maxLen is what the token must fit in. A real access token carries
		// a few more claims, so the margin is the point of the check.
		maxLen int
	}{
		{jwt.MLDSA44, mldsa.MLDSA44(), 3600},
		{jwt.MLDSA65, mldsa.MLDSA65(), 4700},
		{jwt.MLDSA87, mldsa.MLDSA87(), 6400},
	} {
		t.Run(string(tc.alg), func(t *testing.T) {
			t.Parallel()
			key := mldsaKey(t, tc.params)

			signer, err := jwt.NewKeySigner(tc.alg, key, jwt.WithType(jwt.TypeAccessToken))
			require.NoError(t, err)
			verifier, err := jwt.NewKeyVerifier(tc.alg, key.PublicKey(), jwt.RequireType(jwt.TypeAccessToken))
			require.NoError(t, err)

			token, err := signer.Sign(ctx, accessClaims())
			require.NoError(t, err)
			require.Less(t, len(token.Reveal()), tc.maxLen)
			t.Logf("%s token: %d bytes", tc.alg, len(token.Reveal()))

			claims, err := verifier.Verify(ctx, token.Reveal())
			require.NoError(t, err)
			require.Equal(t, "user-1", claims.Subject)

			// One flipped signature character fails verification.
			raw := token.Reveal()
			i := strings.LastIndexByte(raw, '.') + 10
			flipped := raw[:i] + string(raw[i]^1) + raw[i+1:]
			_, err = verifier.Verify(ctx, flipped)
			require.Error(t, err)
		})
	}
}

// The parameter set is part of the algorithm: a key of one set is refused for
// another at construction, not on a live request.
func TestMLDSAParameterSetMustMatch(t *testing.T) {
	t.Parallel()

	key44 := mldsaKey(t, mldsa.MLDSA44())
	_, err := jwt.NewKeySigner(jwt.MLDSA65, key44)
	require.ErrorContains(t, err, "needs an ML-DSA-65 key, got ML-DSA-44")
	_, err = jwt.NewKeyVerifier(jwt.MLDSA65, key44.PublicKey())
	require.Error(t, err)

	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	_, err = jwt.NewKeySigner(jwt.MLDSA65, edKey)
	require.Error(t, err)
}

// A verifier pinned to ML-DSA refuses a token signed with anything else, even
// one that verifies under its own algorithm: the pin is what closes algorithm
// confusion.
func TestMLDSAVerifierRefusesOtherAlgorithms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	edSigner, err := jwt.NewKeySigner(jwt.EdDSA, edKey)
	require.NoError(t, err)
	token, err := edSigner.Sign(ctx, accessClaims())
	require.NoError(t, err)

	key := mldsaKey(t, mldsa.MLDSA65())
	verifier, err := jwt.NewKeyVerifier(jwt.MLDSA65, key.PublicKey())
	require.NoError(t, err)
	_, err = verifier.Verify(ctx, token.Reveal())
	require.Error(t, err)

	// And an ML-DSA-44 token does not pass an ML-DSA-65 verifier.
	key44 := mldsaKey(t, mldsa.MLDSA44())
	signer44, err := jwt.NewKeySigner(jwt.MLDSA44, key44)
	require.NoError(t, err)
	token44, err := signer44.Sign(ctx, accessClaims())
	require.NoError(t, err)
	_, err = verifier.Verify(ctx, token44.Reveal())
	require.Error(t, err)
}

// The house path: generate, write, load the ring, sign with it and verify
// against it.
func TestMLDSAKeyRing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()

	key, err := jwt.GenerateKey(jwt.KeyTypeMLDSA65, 0)
	require.NoError(t, err)
	priv, err := jwt.WritePrivateKey(dir, "2026-12", key)
	require.NoError(t, err)
	require.Equal(t, jwt.MLDSA65, priv.Alg)
	_, err = jwt.WritePublicKey(dir, "2026-12", key.Public())
	require.NoError(t, err)

	ring, err := jwt.LoadKeyRing(dir, "2026-12", ttl)
	require.NoError(t, err)
	require.Equal(t, jwt.MLDSA65, ring.Active().Alg)
	require.Equal(t, priv.ID, ring.Active().ID)

	token, err := ring.Signer().Sign(ctx, accessClaims())
	require.NoError(t, err)
	claims, err := ring.Ring().Verify(ctx, token.Reveal())
	require.NoError(t, err)
	require.Equal(t, "user-1", claims.Subject)
}

func TestMLDSAThumbprintIsStable(t *testing.T) {
	t.Parallel()

	key := mldsaKey(t, mldsa.MLDSA65())
	a, err := jwt.Thumbprint(key.PublicKey())
	require.NoError(t, err)
	b, err := jwt.Thumbprint(key.Public())
	require.NoError(t, err)
	require.Equal(t, a, b)
	require.Len(t, a, 43) // unpadded base64url of SHA-256

	other, err := jwt.Thumbprint(mldsaKey(t, mldsa.MLDSA65()).PublicKey())
	require.NoError(t, err)
	require.NotEqual(t, a, other)
}
