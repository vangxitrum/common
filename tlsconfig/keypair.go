package tlsconfig

import (
	"crypto/tls"
	"os"
	"sync"
	"time"
)

// statInterval bounds how often a handshake looks at the files. A stat per
// handshake is cheap, but a server accepting thousands of connections a second
// has no need to notice a rotation within the same second.
const statInterval = 5 * time.Second

// keyPair is a certificate and key loaded from files and re-read when either
// file changes.
//
// A reload that fails - a rotation caught halfway, with the new certificate
// written and the old key still there - keeps serving the pair it has, and the
// next check tries again. Failing the handshake instead would turn a few
// milliseconds of rotation into an outage.
type keyPair struct {
	certFile, keyFile string
	now               func() time.Time

	mu        sync.Mutex
	cert      *tls.Certificate
	certMod   time.Time
	keyMod    time.Time
	lastCheck time.Time
}

func newKeyPair(certFile, keyFile string) (*keyPair, error) {
	k := &keyPair{certFile: certFile, keyFile: keyFile, now: time.Now}
	if err := k.load(); err != nil {
		return nil, err
	}
	return k, nil
}

// get returns the current pair, reloading it first if a file changed.
func (k *keyPair) get() *tls.Certificate {
	k.mu.Lock()
	defer k.mu.Unlock()

	now := k.now()
	if now.Sub(k.lastCheck) < statInterval {
		return k.cert
	}
	k.lastCheck = now

	certMod, keyMod, err := k.modTimes()
	if err != nil || (certMod.Equal(k.certMod) && keyMod.Equal(k.keyMod)) {
		return k.cert
	}
	if err := k.load(); err != nil {
		mon.Event("tls_cert_reload_failed")
		return k.cert
	}
	mon.Event("tls_cert_reloaded")
	return k.cert
}

// load reads both files and checks the pair before it replaces the current one.
func (k *keyPair) load() error {
	certMod, keyMod, err := k.modTimes()
	if err != nil {
		return err
	}

	cert, err := tls.LoadX509KeyPair(k.certFile, k.keyFile)
	if err != nil {
		return Error.Errorf("loading %s and %s: %w", k.certFile, k.keyFile, err)
	}

	// LoadX509KeyPair fills Leaf from Go 1.23 on.
	now := k.now()
	if leaf := cert.Leaf; leaf != nil {
		if now.After(leaf.NotAfter) {
			return Error.Errorf("certificate %s expired at %s",
				k.certFile, leaf.NotAfter.Format(time.RFC3339))
		}
		if now.Before(leaf.NotBefore) {
			return Error.Errorf("certificate %s is not valid before %s",
				k.certFile, leaf.NotBefore.Format(time.RFC3339))
		}
	}

	k.cert = &cert
	k.certMod, k.keyMod = certMod, keyMod
	k.lastCheck = now
	return nil
}

func (k *keyPair) modTimes() (certMod, keyMod time.Time, err error) {
	certInfo, err := os.Stat(k.certFile)
	if err != nil {
		return time.Time{}, time.Time{}, Error.Errorf(
			"certificate file: %w",
			err,
		)
	}
	keyInfo, err := os.Stat(k.keyFile)
	if err != nil {
		return time.Time{}, time.Time{}, Error.Errorf("key file: %w", err)
	}
	return certInfo.ModTime(), keyInfo.ModTime(), nil
}
