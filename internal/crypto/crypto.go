// Package crypto 负责用户 token 的生成、哈希、加解密，以及从主密钥派生子密钥。
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
)

const base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// GenerateToken 用 crypto/rand 生成 32 字节随机数并编码为 base62。
func GenerateToken() (string, error) {
	return randomBase62(32)
}

// RandomCode 生成 n 字节随机数的 base62 编码，用于设置码、下载码等。
func RandomCode(n int) (string, error) {
	return randomBase62(n)
}

func randomBase62(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("生成随机数失败: %w", err)
	}
	return encodeBase62(b), nil
}

func encodeBase62(b []byte) string {
	num := new(big.Int).SetBytes(b)
	if num.Sign() == 0 {
		return "0"
	}
	base := big.NewInt(62)
	mod := new(big.Int)
	var out []byte
	for num.Sign() > 0 {
		num.DivMod(num, base, mod)
		out = append(out, base62Alphabet[mod.Int64()])
	}
	// 反转
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

// HashToken 返回 token 的 SHA-256 十六进制串。
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// dummyHash 用于用户不存在时做一次同样耗时的比较，避免通过耗时差异判断用户名是否存在。
var dummyHash = HashToken("frp-auth-dummy-token")

// VerifyToken 用常量时间比较 token 与已存哈希。storedHash 为空时仍做一次比较并返回 false。
func VerifyToken(token, storedHash string) bool {
	got := HashToken(token)
	if storedHash == "" {
		subtle.ConstantTimeCompare([]byte(got), []byte(dummyHash))
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(storedHash)) == 1
}

// Keys 是从 secret_key 派生出的两把互不复用的子密钥。
type Keys struct {
	JWT      []byte // 管理员 JWT 签名
	TokenEnc []byte // 用户 token 的 AES-256-GCM 加密
}

// DeriveKeys 用 HKDF-SHA256 从主密钥派生子密钥。
func DeriveKeys(master []byte) (*Keys, error) {
	if len(master) < 32 {
		return nil, errors.New("secret_key 解码后至少需要 32 字节")
	}
	jwtKey, err := hkdf.Key(sha256.New, master, nil, "frp-auth/jwt", 32)
	if err != nil {
		return nil, err
	}
	encKey, err := hkdf.Key(sha256.New, master, nil, "frp-auth/token-enc", 32)
	if err != nil {
		return nil, err
	}
	return &Keys{JWT: jwtKey, TokenEnc: encKey}, nil
}

// Encrypt 用 AES-256-GCM 加密，输出为 nonce || 密文。
func Encrypt(key []byte, plaintext string) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(plaintext), nil), nil
}

// Decrypt 解密 Encrypt 的输出。
func Decrypt(key, data []byte) (string, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("密文长度不足")
	}
	nonce, ct := data[:gcm.NonceSize()], data[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", errors.New("解密失败（secret_key 是否被更换？）")
	}
	return string(pt), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
