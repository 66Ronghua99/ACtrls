package crypto

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"

	"golang.org/x/crypto/argon2"
)

const (
	ArgonTime    = 3
	ArgonMemory  = 64 * 1024
	ArgonThreads = 4
)

func GenerateEd25519Keypair() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

func PublicKeyFingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(sum[:16])
}

func EncodePublicKey(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

func DecodePublicKey(encoded string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid ed25519 public key length: %d", len(raw))
	}
	return ed25519.PublicKey(raw), nil
}

func SignBytes(priv ed25519.PrivateKey, msg []byte) string {
	if len(priv) != ed25519.PrivateKeySize {
		return ""
	}
	sig := ed25519.Sign(priv, msg)
	return base64.StdEncoding.EncodeToString(sig)
}

func VerifyBytes(pub ed25519.PublicKey, msg []byte, sigB64 string) bool {
	if len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(pub, msg, sig)
}

func ChallengeMessage(machineID, nonce string, ts int64) []byte {
	return []byte(fmt.Sprintf("actrls-ws-auth-v1|%s|%s|%d", machineID, nonce, ts))
}

func DeriveOwnerKeyFromPassphrase(passphrase string, salt []byte) (ed25519.PublicKey, ed25519.PrivateKey, error) {
	if len(passphrase) < 8 {
		return nil, nil, fmt.Errorf("vault passphrase must be at least 8 characters")
	}
	if len(salt) < 16 {
		return nil, nil, fmt.Errorf("vault salt must be at least 16 bytes")
	}
	seed := argon2.IDKey([]byte(passphrase), salt, ArgonTime, ArgonMemory, ArgonThreads, ed25519.SeedSize)
	defer clear(seed)
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return pub, priv, nil
}
