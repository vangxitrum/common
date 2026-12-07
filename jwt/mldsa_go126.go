//go:build !go1.27

package jwt

import "crypto"

// mldsaSupported is false: crypto/mldsa arrived in Go 1.27.
const mldsaSupported = false

func mldsaKeyType(any) (string, bool)                      { return "", false }
func mldsaAlgorithmFor(crypto.PublicKey) (Algorithm, bool) { return "", false }
func mldsaJWK(crypto.PublicKey) (any, bool)                { return nil, false }
func mldsaSigner(any) (crypto.Signer, bool)                { return nil, false }

func generateMLDSA(Algorithm) (crypto.Signer, error) { return nil, errMLDSAUnsupported }
