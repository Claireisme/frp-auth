package crypto

import (
	"bytes"
	"strings"
	"testing"
)

func TestGenerateToken(t *testing.T) {
	a, err := GenerateToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := GenerateToken()
	if a == b {
		t.Fatal("两次生成的 token 相同")
	}
	if len(a) < 40 {
		t.Fatalf("token 太短: %d", len(a))
	}
	for _, c := range a {
		if !strings.ContainsRune(base62Alphabet, c) {
			t.Fatalf("非 base62 字符: %q", c)
		}
	}
}

func TestVerifyToken(t *testing.T) {
	h := HashToken("abc")
	if !VerifyToken("abc", h) {
		t.Fatal("正确 token 校验失败")
	}
	if VerifyToken("abd", h) {
		t.Fatal("错误 token 校验通过")
	}
	if VerifyToken("abc", "") {
		t.Fatal("空哈希不应通过")
	}
}

func TestDeriveAndEncrypt(t *testing.T) {
	master := bytes.Repeat([]byte{7}, 32)
	k, err := DeriveKeys(master)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(k.JWT, k.TokenEnc) {
		t.Fatal("两把子密钥不应相同")
	}
	ct, err := Encrypt(k.TokenEnc, "secret-token")
	if err != nil {
		t.Fatal(err)
	}
	pt, err := Decrypt(k.TokenEnc, ct)
	if err != nil || pt != "secret-token" {
		t.Fatalf("解密结果不符: %q %v", pt, err)
	}
	if _, err := Decrypt(k.JWT, ct); err == nil {
		t.Fatal("用错误密钥应解密失败")
	}
	if _, err := Decrypt(k.TokenEnc, []byte{1}); err == nil {
		t.Fatal("过短密文应失败")
	}
	if _, err := DeriveKeys([]byte("short")); err == nil {
		t.Fatal("过短主密钥应失败")
	}
}
