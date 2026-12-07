//go:build go1.27

package jwt

import (
	"crypto"
	"crypto/mldsa"

	gojwt "github.com/golang-jwt/jwt/v5"
)

// mldsaSupported reports whether this build has ML-DSA. It needs Go 1.27,
// whose standard library added crypto/mldsa; the module still builds with Go
// 1.26, where the ML-DSA algorithms fail at construction instead.
const mldsaSupported = true

func init() {
	for _, alg := range []Algorithm{MLDSA44, MLDSA65, MLDSA87} {
		method := &signingMethodMLDSA{alg: alg, params: mldsaParams(alg)}
		gojwt.RegisterSigningMethod(string(alg), func() gojwt.SigningMethod { return method })
	}
}

func mldsaParams(alg Algorithm) mldsa.Parameters {
	switch alg {
	case MLDSA44:
		return mldsa.MLDSA44()
	case MLDSA87:
		return mldsa.MLDSA87()
	default:
		return mldsa.MLDSA65()
	}
}

// signingMethodMLDSA is ML-DSA as a JWS algorithm: the signature is FIPS 204
// ML-DSA over the JWS signing input, with an empty context string, as the
// JOSE draft specifies.
type signingMethodMLDSA struct {
	alg    Algorithm
	params mldsa.Parameters
}

func (m *signingMethodMLDSA) Alg() string { return string(m.alg) }

func (m *signingMethodMLDSA) Sign(signingString string, key any) ([]byte, error) {
	priv, ok := key.(*mldsa.PrivateKey)
	if !ok {
		return nil, gojwt.ErrInvalidKeyType
	}
	// The parameter set is part of the algorithm: an ML-DSA-44 key must not
	// produce a token whose header says ML-DSA-65.
	if priv.PublicKey().Parameters() != m.params {
		return nil, gojwt.ErrInvalidKey
	}
	// Hedged signing (randomized, per FIPS 204's default), with no context.
	return priv.Sign(nil, []byte(signingString), &mldsa.Options{})
}

func (m *signingMethodMLDSA) Verify(signingString string, sig []byte, key any) error {
	pub, ok := key.(*mldsa.PublicKey)
	if !ok {
		return gojwt.ErrInvalidKeyType
	}
	if pub.Parameters() != m.params {
		return gojwt.ErrInvalidKey
	}
	if err := mldsa.Verify(pub, []byte(signingString), sig, &mldsa.Options{}); err != nil {
		return gojwt.ErrSignatureInvalid
	}
	return nil
}

// mldsaKeyType names an ML-DSA key's parameter set, which is the key type the
// algorithm table names.
func mldsaKeyType(key any) (string, bool) {
	switch k := key.(type) {
	case *mldsa.PublicKey:
		return k.Parameters().String(), true
	case *mldsa.PrivateKey:
		return k.PublicKey().Parameters().String(), true
	default:
		return "", false
	}
}

func mldsaAlgorithmFor(pub crypto.PublicKey) (Algorithm, bool) {
	key, ok := pub.(*mldsa.PublicKey)
	if !ok {
		return "", false
	}
	alg := Algorithm(key.Parameters().String())
	return alg, alg.Valid()
}

// mldsaJWK is the canonical AKP JWK of the JOSE draft: the required members
// alg, kty and pub, in lexicographic order.
func mldsaJWK(pub crypto.PublicKey) (any, bool) {
	key, ok := pub.(*mldsa.PublicKey)
	if !ok {
		return nil, false
	}
	return struct {
		Alg string `json:"alg"`
		Kty string `json:"kty"`
		Pub string `json:"pub"`
	}{
		Alg: key.Parameters().String(),
		Kty: "AKP",
		Pub: b64(key.Bytes()),
	}, true
}

func mldsaSigner(parsed any) (crypto.Signer, bool) {
	key, ok := parsed.(*mldsa.PrivateKey)
	return key, ok
}

func generateMLDSA(alg Algorithm) (crypto.Signer, error) {
	key, err := mldsa.GenerateKey(mldsaParams(alg))
	if err != nil {
		return nil, Error.Wrap(err)
	}
	return key, nil
}
