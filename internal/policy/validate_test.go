package policy

import (
	"strings"
	"testing"
)

func TestValidateUsername(t *testing.T) {
	for _, ok := range []string{"mom", "ab", "dad_2", "kid-1", strings.Repeat("a", 32)} {
		if ValidateUsername(ok) != nil {
			t.Errorf("%q 应合法", ok)
		}
	}
	for _, bad := range []string{"", "a", "Mom", "mo.m", "妈妈", "a b", strings.Repeat("a", 33)} {
		if ValidateUsername(bad) == nil {
			t.Errorf("%q 应非法", bad)
		}
	}
}

func TestValidateText(t *testing.T) {
	if err := ValidateText("显示名", "妈妈", 64); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{"a\nb": "控制字符", "a\rb": "控制字符", "x\x00": "控制字符", strings.Repeat("长", 65): "不能超过 64"}
	for in, want := range cases {
		if err := ValidateText("显示名", in, 64); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestDomains(t *testing.T) {
	if NormalizeDomain(" Photos.Example.COM. ") != "photos.example.com" {
		t.Fatal("NormalizeDomain 结果不符")
	}
	for _, ok := range []string{"mom-nas", "a", "a1"} {
		if ValidateSubdomain(ok) != nil {
			t.Errorf("子域名 %q 应合法", ok)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "a.b", "A", "a_b"} {
		if ValidateSubdomain(bad) == nil {
			t.Errorf("子域名 %q 应非法", bad)
		}
	}
	host := "home.example.com"
	for _, ok := range []string{"photos.example.com", "a.b.c.org", "example.com"} {
		if err := ValidateCustomDomain(ok, host); err != nil {
			t.Errorf("域名 %q 应合法: %v", ok, err)
		}
	}
	bad := map[string]string{
		"localhost":                       "格式不正确",
		"a..b":                            "格式不正确",
		"-a.com":                          "格式不正确",
		"dad.home.example.com":            "不能落在",
		"home.example.com":                "不能落在",
		strings.Repeat("a.", 130) + "com": "过长",
	}
	for d, want := range bad {
		if err := ValidateCustomDomain(d, host); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", d, err)
		}
	}
	if ValidateCustomDomain("x.home.example.com", "") != nil {
		t.Error("未配置 subdomain_host 时不做后缀限制")
	}
}

func TestValidateTypesAndBandwidth(t *testing.T) {
	if ValidateTypes([]string{"tcp", "xtcp"}) != nil {
		t.Fatal("合法类型被拒")
	}
	if ValidateTypes(nil) == nil || ValidateTypes([]string{"ftp"}) == nil {
		t.Fatal("非法类型应被拒")
	}
	for _, ok := range []string{"", "512KB", "2MB"} {
		if ValidateBandwidth(ok) != nil {
			t.Errorf("%q 应合法", ok)
		}
	}
	for _, bad := range []string{"2mb", "0MB", "2GB", "MB", "1.5MB"} {
		if ValidateBandwidth(bad) == nil {
			t.Errorf("%q 应非法", bad)
		}
	}
}

func TestPortRanges(t *testing.T) {
	others := []PortRange{{"mom", 10000, 10099}, {"dad", 10200, 10299}}
	if err := ValidatePortRange(10100, 10199, 10000, 19999, others); err != nil {
		t.Fatal(err)
	}
	bad := map[[2]int]string{
		{10199, 10100}: "起点不能大于终点",
		{9000, 9100}:   "必须在 10000-19999 之内",
		{19900, 20000}: "必须在",
		{10050, 10150}: "与用户 mom 的 10000-10099 重叠",
		{10299, 10300}: "与用户 dad",
	}
	for r, want := range bad {
		if err := ValidatePortRange(r[0], r[1], 10000, 19999, others); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", r, err)
		}
	}
	if a, b, ok := NextFreeBlock(10000, 19999, 100, others); !ok || a != 10100 || b != 10199 {
		t.Fatalf("NextFreeBlock 得到 %d-%d %v", a, b, ok)
	}
	if _, _, ok := NextFreeBlock(10000, 10099, 100, others); ok {
		t.Fatal("应无空闲端口段")
	}
}
