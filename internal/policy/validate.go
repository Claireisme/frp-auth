package policy

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"unicode"

	"frp-auth/internal/model"
)

var (
	usernameRe  = regexp.MustCompile(`^[a-z0-9_-]{2,32}$`)
	labelRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	bandwidthRe = regexp.MustCompile(`^[1-9][0-9]{0,8}(KB|MB)$`)
)

// ValidateUsername 校验用户名（即 frpc 的 user 字段）。
func ValidateUsername(s string) error {
	if !usernameRe.MatchString(s) {
		return errors.New("用户名只能包含小写字母、数字、- 和 _，长度 2-32")
	}
	return nil
}

// ValidateText 校验显示名、备注等自由文本：不得含控制字符（防止注入 frpc.toml），且不超过 max 个字符。
func ValidateText(field, s string, max int) error {
	if len([]rune(s)) > max {
		return fmt.Errorf("%s 不能超过 %d 个字符", field, max)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s 不能包含换行或控制字符", field)
		}
	}
	return nil
}

// NormalizeDomain 小写并去掉首尾空白与末尾的点。
func NormalizeDomain(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// ValidateSubdomain 校验子域名前缀（单个 DNS 标签）。
func ValidateSubdomain(s string) error {
	if !labelRe.MatchString(s) {
		return fmt.Errorf("子域名前缀 %q 格式不正确（小写字母、数字、-，不能以 - 开头或结尾）", s)
	}
	return nil
}

// ValidateCustomDomain 校验完整域名，且不得落在 subdomainHost 之下（否则可绕过子域名分配）。
func ValidateCustomDomain(d, subdomainHost string) error {
	if len(d) > 253 {
		return fmt.Errorf("域名 %q 过长", d)
	}
	labels := strings.Split(d, ".")
	if len(labels) < 2 {
		return fmt.Errorf("域名 %q 格式不正确", d)
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return fmt.Errorf("域名 %q 格式不正确", d)
		}
	}
	if subdomainHost != "" && (d == subdomainHost || strings.HasSuffix(d, "."+subdomainHost)) {
		return fmt.Errorf("自定义域名不能落在 %s 之下，请改用子域名", subdomainHost)
	}
	return nil
}

// ParseCIDRs 解析访问者白名单；单个 IP 视为 /32 或 /128。
func ParseCIDRs(items []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("CIDR %q 格式不正确", s)
		}
		out = append(out, netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()))
	}
	return out, nil
}

// ValidateTypes 校验代理类型列表。
func ValidateTypes(types []string) error {
	if len(types) == 0 {
		return errors.New("至少需要一种代理类型")
	}
	for _, t := range types {
		if !HasType(model.AllProxyTypes, t) {
			return fmt.Errorf("未知的代理类型 %q，可选：%s", t, strings.Join(model.AllProxyTypes, ","))
		}
	}
	return nil
}

// ValidateBandwidth 校验带宽格式，与 frp 一致：正整数 + KB/MB；空表示不限。
func ValidateBandwidth(s string) error {
	if s == "" || bandwidthRe.MatchString(s) {
		return nil
	}
	return fmt.Errorf("带宽 %q 格式不正确，应为如 512KB 或 2MB", s)
}

// PortRange 是某个用户占用的端口段。
type PortRange struct {
	Owner string
	Min   int
	Max   int
}

// ValidatePortRange 校验端口段：min ≤ max，落在 allow_ports 内，且与其他用户不重叠。
func ValidatePortRange(min, max, allowMin, allowMax int, others []PortRange) error {
	if min > max {
		return errors.New("端口段起点不能大于终点")
	}
	if min < allowMin || max > allowMax {
		return fmt.Errorf("端口段 %d-%d 必须在 %d-%d 之内", min, max, allowMin, allowMax)
	}
	for _, o := range others {
		if min <= o.Max && o.Min <= max {
			return fmt.Errorf("端口段 %d-%d 与用户 %s 的 %d-%d 重叠", min, max, o.Owner, o.Min, o.Max)
		}
	}
	return nil
}

// NextFreeBlock 按 block 大小从 allowMin 起对齐寻找第一个不与他人重叠的端口段。
func NextFreeBlock(allowMin, allowMax, block int, others []PortRange) (int, int, bool) {
	for start := allowMin; start+block-1 <= allowMax; start += block {
		end := start + block - 1
		if ValidatePortRange(start, end, allowMin, allowMax, others) == nil {
			return start, end, true
		}
	}
	return 0, 0, false
}
