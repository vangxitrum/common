package jwt

// errMLDSAUnsupported is what an ML-DSA algorithm fails with in a Go 1.26
// build.
var errMLDSAUnsupported = Error.Errorf("ML-DSA needs Go 1.27 or later (crypto/mldsa); this binary was built with an older Go")

func isMLDSA(alg Algorithm) bool {
	switch alg {
	case MLDSA44, MLDSA65, MLDSA87:
		return true
	default:
		return false
	}
}
