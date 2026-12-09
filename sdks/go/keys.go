package mynofy

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
)

// Key holds an application credential. Persistence remains the caller's responsibility.
type Key struct {
	private ed25519.PrivateKey
	pq      *mldsa.PrivateKey
}

var pkcs8v2 = []byte{0x30, 0x51, 0x02, 0x01, 0x01, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x04, 0x22, 0x04, 0x20}

func GenerateKey() (*Key, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Key{private: key}, nil
}

// GeneratePostQuantumKey generates an ML-DSA-65 application credential.
func GeneratePostQuantumKey() (*Key, error) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return nil, err
	}
	return &Key{pq: key}, nil
}

func (k *Key) valid() bool {
	return k != nil && (k.pq != nil || len(k.private) == ed25519.PrivateKeySize)
}

func (k *Key) Algorithm() string {
	if k.pq != nil {
		return "ml-dsa-65"
	}
	return "ed25519"
}

func (k *Key) sign(message []byte) ([]byte, error) {
	if k.pq != nil {
		return k.pq.Sign(nil, message, nil)
	}
	return ed25519.Sign(k.private, message), nil
}

// ParseKey accepts canonical Ed25519 PKCS#8 v1, the Ed25519 v2 form with a
// matching public key, and canonical seed-only ML-DSA-65 PKCS#8 v1.
func ParseKey(der []byte) (*Key, error) {
	if len(der) == 83 && bytes.Equal(der[:16], pkcs8v2) && bytes.Equal(der[48:51], []byte{0x81, 0x21, 0}) {
		key := ed25519.NewKeyFromSeed(der[16:48])
		if subtle.ConstantTimeCompare(key.Public().(ed25519.PublicKey), der[51:]) != 1 {
			return nil, errors.New("PKCS#8 public key mismatch")
		}
		return &Key{private: key}, nil
	}
	value, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New("invalid PKCS#8 credential")
	}
	if pq, ok := value.(*mldsa.PrivateKey); ok {
		canonical, err := x509.MarshalPKCS8PrivateKey(pq)
		if err != nil || !bytes.Equal(canonical, der) || pq.PublicKey().Parameters() != mldsa.MLDSA65() {
			return nil, errors.New("expected canonical seed-only ML-DSA-65 PKCS#8")
		}
		return &Key{pq: pq}, nil
	}
	key, ok := value.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("expected Ed25519 or ML-DSA-65 key")
	}
	canonical, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil || !bytes.Equal(canonical, der) {
		return nil, errors.New("expected canonical PKCS#8 v1 or exact Rust v2 key")
	}
	return &Key{private: key}, nil
}
func (k *Key) PublicKey() []byte {
	if k.pq != nil {
		return k.pq.PublicKey().Bytes()
	}
	return append([]byte(nil), k.private.Public().(ed25519.PublicKey)...)
}
func (k *Key) TokenID() string {
	sum := sha256.Sum256(k.PublicKey())
	return k.Algorithm() + ":" + b64(sum[:])
}
func (k *Key) ClientID() string { return "client:" + k.TokenID() }

// PrivateBytes exports PKCS#8 DER with an embedded public key in Ed25519 v2
// or a seed-only private key in ML-DSA-65 v1. Store it with private permissions.
func (k *Key) PrivateBytes() []byte {
	if k.pq != nil {
		// Its parameter set is fixed at generation or import.
		encoded, err := x509.MarshalPKCS8PrivateKey(k.pq)
		if err != nil {
			return nil
		}
		return encoded
	}
	out := append([]byte(nil), pkcs8v2...)
	out = append(out, k.private.Seed()...)
	out = append(out, 0x81, 0x21, 0)
	return append(out, k.PublicKey()...)
}
func b64(data []byte) string { return base64.StdEncoding.EncodeToString(data) }
func unb64(value string, size int) ([]byte, error) {
	out, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || b64(out) != value || size >= 0 && len(out) != size {
		return nil, errors.New("invalid canonical Base64")
	}
	return out, nil
}
func authBytes(nonce, public []byte, owner string) []byte {
	out := append([]byte("mynofy-client-auth-v1\x00"), nonce...)
	out = append(out, public...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(owner)))
	return append(out, []byte(owner)...)
}
