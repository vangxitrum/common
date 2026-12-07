//go:build go1.27

package main_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.internal/tuan.quang.tran/aioz-common/jwt"
)

// A post-quantum key pair loads into a key ring and signs tokens the ring
// verifies, exactly like the classical ones.
func TestKeygenMLDSA(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	for _, tc := range []struct {
		keyType string
		alg     jwt.Algorithm
	}{
		{"ml-dsa-65", jwt.MLDSA65},
		{"ml-dsa-44", jwt.MLDSA44},
	} {
		t.Run(tc.keyType, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "keys")

			stdout, stderr, code := run(t, "jwt", "keygen", "--dir", dir, "--name", "2026-12", "--type", tc.keyType)
			require.Zero(t, code, stderr)
			require.Contains(t, stdout, "alg:     "+string(tc.alg))

			keys, err := jwt.LoadKeyRing(dir, "2026-12", jwt.KeyRingOptions{
				Signer: []jwt.SignerOption{jwt.WithTTL(time.Minute)},
			})
			require.NoError(t, err)
			require.Equal(t, tc.alg, keys.Active().Alg)

			token, err := keys.Signer().Sign(ctx, jwt.Claims{Subject: "user-1"})
			require.NoError(t, err)
			claims, err := keys.Ring().Verify(ctx, token.Reveal())
			require.NoError(t, err)
			require.Equal(t, "user-1", claims.Subject)
		})
	}
}
