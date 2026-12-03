// Copyright (c) 2026 clxtch.dev
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/argon2"
)

const prefix = "$argon2id$v=19$m=65536,t=3,p=2$"

func Token() string {
	data := make([]byte, 32)
	rand.Read(data)
	return base64.RawURLEncoding.EncodeToString(data)
}

func Digest(key []byte, domain, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(domain + "\x00" + value))
	return mac.Sum(nil)
}

func Hash(password string) (string, error) {
	if len(password) < 12 || len(password) > 256 {
		return "", errors.New("password must be between 12 and 256 bytes")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	out := argon2.IDKey([]byte(password), salt, 3, 65536, 2, 32)
	return prefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(out), nil
}

func Verify(hash, password string) bool {
	if !strings.HasPrefix(hash, prefix) || len(password) > 256 {
		return false
	}
	salt, value, ok := strings.Cut(strings.TrimPrefix(hash, prefix), "$")
	if !ok {
		return false
	}
	decodedSalt, e1 := base64.RawStdEncoding.DecodeString(salt)
	decodedValue, e2 := base64.RawStdEncoding.DecodeString(value)
	if e1 != nil || e2 != nil || len(decodedSalt) != 16 || len(decodedValue) != 32 {
		return false
	}
	check := argon2.IDKey([]byte(password), decodedSalt, 3, 65536, 2, 32)
	return subtle.ConstantTimeCompare(check, decodedValue) == 1
}
