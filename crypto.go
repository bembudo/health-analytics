package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	secretKeyEnv       = "HEALTH_ANALYTICS_SECRET_KEY"
	encryptionKeyBytes = 32
	encryptedPrefix    = "enc:v1:"
)

type secretBox struct {
	aead cipher.AEAD
}

func loadSecretKey() ([]byte, error) {
	value := strings.TrimSpace(os.Getenv(secretKeyEnv))
	if value == "" {
		return nil, fmt.Errorf("%s is not set; generate a key with: openssl rand -base64 32", secretKeyEnv)
	}
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(key) != encryptionKeyBytes {
		return nil, fmt.Errorf("%s must be 32 random bytes in base64; generate one with: openssl rand -base64 32", secretKeyEnv)
	}
	return key, nil
}

func newSecretBox(key []byte) (*secretBox, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("failed to create cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("failed to create cipher mode: %w", err)
	}
	return &secretBox{aead: aead}, nil
}

func isEncrypted(value string) bool {
	return strings.HasPrefix(value, encryptedPrefix)
}

func (sb *secretBox) seal(plain, context string) (string, error) {
	nonce := make([]byte, sb.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("failed to generate nonce: %w", err)
	}
	sealed := sb.aead.Seal(nonce, nonce, []byte(plain), []byte(context))
	return encryptedPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func (sb *secretBox) open(value, context string) (string, error) {
	encoded, ok := strings.CutPrefix(value, encryptedPrefix)
	if !ok {
		return "", errors.New("value is not encrypted")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	nonceSize := sb.aead.NonceSize()
	if err != nil || len(raw) < nonceSize {
		return "", errors.New("encrypted value is malformed")
	}
	plain, err := sb.aead.Open(nil, raw[:nonceSize], raw[nonceSize:], []byte(context))
	if err != nil {
		return "", errors.New("wrong encryption key or tampered data")
	}
	return string(plain), nil
}
