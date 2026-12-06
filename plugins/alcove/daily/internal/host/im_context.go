package host

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
)

const imContextPurpose = "precinct/alcove/daily/wechat/reply-context/v1"

func weChatContextCipher(botToken string) (cipher.AEAD, error) {
	if botToken == "" {
		return nil, errors.New("missing WeChat bot token")
	}
	key, err := hkdf.Key(sha256.New, []byte(botToken), nil, imContextPurpose, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	// Seal prefixes a fresh random nonce to each ciphertext.
	return cipher.NewGCMWithRandomNonce(block)
}

func imContextAAD(channel, ref, targetID string) []byte {
	return []byte(channel + "\x00" + ref + "\x00" + targetID)
}
