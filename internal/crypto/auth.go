package crypto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	maxArgonMemory  uint32 = 512 * 1024 // 512 MiB in KiB
	maxArgonTime    uint32 = 64
	maxArgonThreads uint8  = 64
	maxArgonKeyLen         = 1024
)

func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", fmt.Errorf("password must be at least 8 characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon2.IDKey([]byte(password), salt, ArgonTime, ArgonMemory, ArgonThreads, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		ArgonMemory, ArgonTime, ArgonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash),
	), nil
}

func VerifyPassword(password, encodedHash string) (bool, error) {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, fmt.Errorf("invalid argon2id hash format")
	}
	if parts[2] != "v=19" {
		return false, fmt.Errorf("unsupported argon2id version: %s", parts[2])
	}
	memory, timeCost, threads, err := parseArgon2Params(parts[3])
	if err != nil {
		return false, err
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("decode argon2 salt: %w", err)
	}
	if len(salt) == 0 {
		return false, fmt.Errorf("argon2 salt must not be empty")
	}
	expected, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil {
		return false, fmt.Errorf("decode argon2 hash: %w", err)
	}
	if len(expected) == 0 || len(expected) > maxArgonKeyLen {
		return false, fmt.Errorf("invalid argon2 hash length: %d", len(expected))
	}
	computed := argon2.IDKey([]byte(password), salt, timeCost, memory, threads, uint32(len(expected)))
	return subtle.ConstantTimeCompare(computed, expected) == 1, nil
}

func parseArgon2Params(s string) (memory, timeCost uint32, threads uint8, err error) {
	fields := strings.Split(s, ",")
	if len(fields) != 3 {
		return 0, 0, 0, fmt.Errorf("parse argon2 params: expected 3 fields")
	}
	mStr, ok := strings.CutPrefix(fields[0], "m=")
	if !ok {
		return 0, 0, 0, fmt.Errorf("parse argon2 params: missing memory param")
	}
	tStr, ok := strings.CutPrefix(fields[1], "t=")
	if !ok {
		return 0, 0, 0, fmt.Errorf("parse argon2 params: missing time param")
	}
	pStr, ok := strings.CutPrefix(fields[2], "p=")
	if !ok {
		return 0, 0, 0, fmt.Errorf("parse argon2 params: missing threads param")
	}

	mVal, err := strconv.ParseUint(mStr, 10, 32)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse argon2 memory: %w", err)
	}
	tVal, err := strconv.ParseUint(tStr, 10, 32)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse argon2 time: %w", err)
	}
	pVal, err := strconv.ParseUint(pStr, 10, 8)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("parse argon2 threads: %w", err)
	}

	memory = uint32(mVal)
	timeCost = uint32(tVal)
	threads = uint8(pVal)

	if memory == 0 || memory > maxArgonMemory {
		return 0, 0, 0, fmt.Errorf("argon2 memory out of range: %d", memory)
	}
	if timeCost == 0 || timeCost > maxArgonTime {
		return 0, 0, 0, fmt.Errorf("argon2 time out of range: %d", timeCost)
	}
	if threads == 0 || threads > maxArgonThreads {
		return 0, 0, 0, fmt.Errorf("argon2 threads out of range: %d", threads)
	}
	return memory, timeCost, threads, nil
}

func GenerateTOTPSecret() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw), nil
}

func ComputeTOTP(secret string, ts time.Time) (string, error) {
	if ts.Unix() < 0 {
		return "", fmt.Errorf("totp timestamp must not be negative")
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil {
		return "", fmt.Errorf("decode totp secret: %w", err)
	}
	if len(key) == 0 {
		return "", fmt.Errorf("totp secret must not be empty")
	}
	counter := uint64(ts.Unix() / 30)
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset])&0x7f)<<24 |
		(uint32(sum[offset+1])&0xff)<<16 |
		(uint32(sum[offset+2])&0xff)<<8 |
		(uint32(sum[offset+3]) & 0xff)
	return fmt.Sprintf("%06d", code%1000000), nil
}

func VerifyTOTP(secret, code string, now time.Time) bool {
	if now.Unix() < 0 {
		return false
	}
	code = strings.TrimSpace(code)
	if len(code) != 6 || !isASCIIDigits(code) {
		return false
	}
	matched := 0
	for _, skew := range []time.Duration{-30 * time.Second, 0, 30 * time.Second} {
		expected, err := ComputeTOTP(secret, now.Add(skew))
		if err == nil {
			matched |= subtle.ConstantTimeCompare([]byte(code), []byte(expected))
		}
	}
	return matched == 1
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func GenerateRecoveryCodes(n int) ([]string, error) {
	if n <= 0 {
		return nil, fmt.Errorf("recovery code count must be positive")
	}
	codes := make([]string, 0, n)
	for i := 0; i < n; i++ {
		raw := make([]byte, 5)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		h := strings.ToUpper(hex.EncodeToString(raw))
		codes = append(codes, h[:5]+"-"+h[5:])
	}
	return codes, nil
}

func RandomToken(prefix string, numBytes int) (string, error) {
	if numBytes <= 0 {
		return "", fmt.Errorf("token byte length must be positive")
	}
	raw := make([]byte, numBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(raw), nil
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
