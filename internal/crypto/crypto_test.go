package crypto

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestOwnerKeyDerivationAndSigning(t *testing.T) {
	salt := []byte("0123456789abcdef")
	pub1, priv1, err := DeriveOwnerKeyFromPassphrase("my-strong-vault-pass", salt)
	if err != nil {
		t.Fatalf("derive 1 failed: %v", err)
	}
	pub2, priv2, err := DeriveOwnerKeyFromPassphrase("my-strong-vault-pass", salt)
	if err != nil {
		t.Fatalf("derive 2 failed: %v", err)
	}
	if !bytes.Equal(pub1, pub2) || !bytes.Equal(priv1, priv2) {
		t.Fatalf("derived keys must be deterministic")
	}

	pubDiffPass, _, err := DeriveOwnerKeyFromPassphrase("different-vault-pass", salt)
	if err != nil {
		t.Fatalf("derive diff pass failed: %v", err)
	}
	if bytes.Equal(pub1, pubDiffPass) {
		t.Fatalf("different passphrases must derive different keys")
	}

	pubDiffSalt, _, err := DeriveOwnerKeyFromPassphrase("my-strong-vault-pass", []byte("fedcba9876543210"))
	if err != nil {
		t.Fatalf("derive diff salt failed: %v", err)
	}
	if bytes.Equal(pub1, pubDiffSalt) {
		t.Fatalf("different salts must derive different keys")
	}

	if _, _, err := DeriveOwnerKeyFromPassphrase("short", salt); err == nil {
		t.Fatalf("expected error for short passphrase")
	}
	if _, _, err := DeriveOwnerKeyFromPassphrase("my-strong-vault-pass", []byte("short-salt")); err == nil {
		t.Fatalf("expected error for short salt")
	}

	msg := []byte("canonical-payload")
	sig := SignBytes(priv1, msg)
	if sig == "" {
		t.Fatalf("expected non-empty signature")
	}
	if !VerifyBytes(pub1, msg, sig) {
		t.Fatalf("expected valid signature")
	}
	if VerifyBytes(pub1, []byte("tampered-payload"), sig) {
		t.Fatalf("expected tampered payload to fail verification")
	}
	if VerifyBytes(pubDiffPass, msg, sig) {
		t.Fatalf("expected wrong public key to fail verification")
	}
}

func TestEd25519KeypairEncodeDecodeFingerprintAndGuards(t *testing.T) {
	pub, priv, err := GenerateEd25519Keypair()
	if err != nil {
		t.Fatalf("GenerateEd25519Keypair: %v", err)
	}
	if len(pub) != ed25519.PublicKeySize || len(priv) != ed25519.PrivateKeySize {
		t.Fatalf("unexpected key lengths: pub=%d priv=%d", len(pub), len(priv))
	}

	encoded := EncodePublicKey(pub)
	decoded, err := DecodePublicKey(encoded)
	if err != nil {
		t.Fatalf("DecodePublicKey: %v", err)
	}
	if !bytes.Equal(pub, decoded) {
		t.Fatalf("decoded public key does not match original")
	}

	if _, err := DecodePublicKey("not-valid-base64!!!"); err == nil {
		t.Fatalf("expected error for invalid base64")
	}
	if _, err := DecodePublicKey(base64.StdEncoding.EncodeToString([]byte("too-short"))); err == nil {
		t.Fatalf("expected error for short public key")
	}

	fp1 := PublicKeyFingerprint(pub)
	fp2 := PublicKeyFingerprint(decoded)
	if fp1 != fp2 {
		t.Fatalf("fingerprint must be deterministic: %s vs %s", fp1, fp2)
	}
	if !regexp.MustCompile(`^ed25519:[0-9a-f]{32}$`).MatchString(fp1) {
		t.Fatalf("unexpected fingerprint format: %s", fp1)
	}

	msg := ChallengeMessage("machine-1", "nonce-abc", 1796220000)
	if string(msg) != "actrls-ws-auth-v1|machine-1|nonce-abc|1796220000" {
		t.Fatalf("unexpected challenge message: %q", string(msg))
	}

	sig := SignBytes(priv, msg)
	if !VerifyBytes(pub, msg, sig) {
		t.Fatalf("expected valid signature for challenge message")
	}

	// Guard checks: invalid key lengths must not panic.
	if got := SignBytes(nil, msg); got != "" {
		t.Fatalf("expected empty signature for nil private key, got %q", got)
	}
	if got := SignBytes(ed25519.PrivateKey(make([]byte, 32)), msg); got != "" {
		t.Fatalf("expected empty signature for short private key, got %q", got)
	}
	if VerifyBytes(nil, msg, sig) {
		t.Fatalf("expected false for nil public key")
	}
	if VerifyBytes(ed25519.PublicKey([]byte("short")), msg, sig) {
		t.Fatalf("expected false for short public key")
	}
	if VerifyBytes(pub, msg, "not-base64!!!") {
		t.Fatalf("expected false for invalid base64 signature")
	}
	if VerifyBytes(pub, msg, base64.StdEncoding.EncodeToString([]byte("short-sig"))) {
		t.Fatalf("expected false for short signature")
	}
}

func TestPasswordHashAndVerify(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatalf("expected error for short password")
	}

	hash1, err := HashPassword("super-secret-pass")
	if err != nil {
		t.Fatalf("HashPassword 1: %v", err)
	}
	hash2, err := HashPassword("super-secret-pass")
	if err != nil {
		t.Fatalf("HashPassword 2: %v", err)
	}
	if hash1 == hash2 {
		t.Fatalf("expected unique salts per password hash")
	}

	ok, err := VerifyPassword("super-secret-pass", hash1)
	if err != nil || !ok {
		t.Fatalf("expected password verification to pass, ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword("wrong-password", hash1)
	if err != nil || ok {
		t.Fatalf("expected wrong password to fail, ok=%v err=%v", ok, err)
	}

	saltB64 := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	hashB64 := base64.RawStdEncoding.EncodeToString(make([]byte, 32))

	malformed := []struct {
		name string
		hash string
	}{
		{"empty", ""},
		{"wrong_parts", "$argon2id$v=19$m=65536,t=3,p=4$" + saltB64},
		{"leading_garbage", "junk$argon2id$v=19$m=65536,t=3,p=4$" + saltB64 + "$" + hashB64},
		{"wrong_algo", "$argon2i$v=19$m=65536,t=3,p=4$" + saltB64 + "$" + hashB64},
		{"wrong_version", "$argon2id$v=18$m=65536,t=3,p=4$" + saltB64 + "$" + hashB64},
		{"zero_memory", "$argon2id$v=19$m=0,t=3,p=4$" + saltB64 + "$" + hashB64},
		{"excessive_memory", "$argon2id$v=19$m=524289,t=3,p=4$" + saltB64 + "$" + hashB64},
		{"zero_time", "$argon2id$v=19$m=65536,t=0,p=4$" + saltB64 + "$" + hashB64},
		{"excessive_time", "$argon2id$v=19$m=65536,t=65,p=4$" + saltB64 + "$" + hashB64},
		{"zero_threads", "$argon2id$v=19$m=65536,t=3,p=0$" + saltB64 + "$" + hashB64},
		{"excessive_threads", "$argon2id$v=19$m=65536,t=3,p=65$" + saltB64 + "$" + hashB64},
		{"trailing_param_junk", "$argon2id$v=19$m=65536,t=3,p=4extra$" + saltB64 + "$" + hashB64},
		{"negative_param", "$argon2id$v=19$m=-1,t=3,p=4$" + saltB64 + "$" + hashB64},
		{"empty_salt", "$argon2id$v=19$m=65536,t=3,p=4$$" + hashB64},
		{"empty_hash", "$argon2id$v=19$m=65536,t=3,p=4$" + saltB64 + "$"},
		{"bad_salt_b64", "$argon2id$v=19$m=65536,t=3,p=4$!!!$" + hashB64},
		{"bad_hash_b64", "$argon2id$v=19$m=65536,t=3,p=4$" + saltB64 + "$!!!"},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := VerifyPassword("super-secret-pass", tc.hash)
			if err == nil || ok {
				t.Fatalf("expected error and ok=false for %s, got ok=%v err=%v", tc.name, ok, err)
			}
		})
	}
}

func TestTOTP(t *testing.T) {
	// RFC 6238 SHA-1 test vectors (6-digit truncation of standard 8-digit vectors).
	rfcSecret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // "12345678901234567890"
	vectors := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1234567890, "005924"},
	}
	for _, v := range vectors {
		got, err := ComputeTOTP(rfcSecret, time.Unix(v.unix, 0))
		if err != nil {
			t.Fatalf("ComputeTOTP(%d): %v", v.unix, err)
		}
		if got != v.want {
			t.Fatalf("ComputeTOTP(%d) = %s, want %s", v.unix, got, v.want)
		}
	}

	secret, err := GenerateTOTPSecret()
	if err != nil {
		t.Fatalf("GenerateTOTPSecret: %v", err)
	}
	if len(secret) != 32 {
		t.Fatalf("expected 32-char unpadded base32 secret, got len=%d (%q)", len(secret), secret)
	}

	now := time.Unix(1796220000, 0)
	code, err := ComputeTOTP(secret, now)
	if err != nil {
		t.Fatalf("ComputeTOTP: %v", err)
	}
	if !VerifyTOTP(secret, code, now) {
		t.Fatalf("expected current TOTP to verify")
	}
	if !VerifyTOTP(strings.ToLower(secret), " "+code+" ", now) {
		t.Fatalf("expected case-insensitive secret and trimmed code to verify")
	}
	if !VerifyTOTP(secret, code, now.Add(-30*time.Second)) {
		t.Fatalf("expected -1 step skew TOTP to verify")
	}
	if !VerifyTOTP(secret, code, now.Add(30*time.Second)) {
		t.Fatalf("expected +1 step skew TOTP to verify")
	}
	if VerifyTOTP(secret, code, now.Add(60*time.Second)) {
		t.Fatalf("expected +2 step skew TOTP to fail")
	}
	if VerifyTOTP(secret, code, now.Add(-60*time.Second)) {
		t.Fatalf("expected -2 step skew TOTP to fail")
	}

	// Edge cases & invalid inputs.
	if _, err := ComputeTOTP(secret, time.Unix(-1, 0)); err == nil {
		t.Fatalf("expected error for negative timestamp")
	}
	if _, err := ComputeTOTP("", now); err == nil {
		t.Fatalf("expected error for empty secret")
	}
	if _, err := ComputeTOTP("   ", now); err == nil {
		t.Fatalf("expected error for whitespace-only secret")
	}
	if _, err := ComputeTOTP("INVALID!BASE32", now); err == nil {
		t.Fatalf("expected error for invalid base32 secret")
	}

	for _, badCode := range []string{"", "12345", "1234567", "12345a", "abcdef", "١٢٣٤٥٦"} {
		if VerifyTOTP(secret, badCode, now) {
			t.Fatalf("expected VerifyTOTP to reject malformed code %q", badCode)
		}
	}
	if VerifyTOTP(secret, code, time.Unix(-10, 0)) {
		t.Fatalf("expected VerifyTOTP to reject negative timestamp")
	}

	// Near-epoch timestamp (now=10s): -30s step is negative, current step still verifies.
	epochCode, err := ComputeTOTP(secret, time.Unix(10, 0))
	if err != nil {
		t.Fatalf("ComputeTOTP(10): %v", err)
	}
	if !VerifyTOTP(secret, epochCode, time.Unix(10, 0)) {
		t.Fatalf("expected near-epoch TOTP to verify")
	}
}

func TestRecoveryCodes(t *testing.T) {
	if _, err := GenerateRecoveryCodes(0); err == nil {
		t.Fatalf("expected error for n=0")
	}
	if _, err := GenerateRecoveryCodes(-3); err == nil {
		t.Fatalf("expected error for negative n")
	}

	codes, err := GenerateRecoveryCodes(8)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	if len(codes) != 8 {
		t.Fatalf("expected 8 codes, got %d", len(codes))
	}
	re := regexp.MustCompile(`^[0-9A-F]{5}-[0-9A-F]{5}$`)
	seen := make(map[string]struct{}, len(codes))
	for _, c := range codes {
		if !re.MatchString(c) {
			t.Fatalf("recovery code %q does not match XXXXX-XXXXX format", c)
		}
		if _, dup := seen[c]; dup {
			t.Fatalf("duplicate recovery code generated: %q", c)
		}
		seen[c] = struct{}{}
	}
}

func TestRandomTokenAndHashToken(t *testing.T) {
	if _, err := RandomToken("actrl_", 0); err == nil {
		t.Fatalf("expected error for numBytes=0")
	}
	if _, err := RandomToken("actrl_", -4); err == nil {
		t.Fatalf("expected error for negative numBytes")
	}

	tok1, err := RandomToken("actrl_rt_", 32)
	if err != nil {
		t.Fatalf("RandomToken 1: %v", err)
	}
	tok2, err := RandomToken("actrl_rt_", 32)
	if err != nil {
		t.Fatalf("RandomToken 2: %v", err)
	}
	if !strings.HasPrefix(tok1, "actrl_rt_") {
		t.Fatalf("expected prefix actrl_rt_, got %q", tok1)
	}
	if len(tok1) != len("actrl_rt_")+64 {
		t.Fatalf("unexpected token length: %d", len(tok1))
	}
	if tok1 == tok2 {
		t.Fatalf("expected distinct random tokens")
	}

	// Known SHA-256 test vector for "abc".
	const wantABC = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := HashToken("abc"); got != wantABC {
		t.Fatalf("HashToken(abc) = %s, want %s", got, wantABC)
	}
	if HashToken(tok1) != HashToken(tok1) {
		t.Fatalf("HashToken must be deterministic")
	}
	if HashToken(tok1) == HashToken(tok2) {
		t.Fatalf("distinct tokens must produce distinct hashes")
	}
}
