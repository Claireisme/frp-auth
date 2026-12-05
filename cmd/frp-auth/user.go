package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"frp-auth/internal/config"
	"frp-auth/internal/model"
	"frp-auth/internal/usersvc"
)

func cmdUser(path string, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("用法：frp-auth user add|list|enable|disable|reset-token|expire|domain|config ...")
	}
	e, err := openEnv(path)
	if err != nil {
		return err
	}
	defer e.store.Close()
	svc := e.userService("cli")

	sub, args := args[0], args[1:]
	switch sub {
	case "add":
		return userAdd(e.cfg, svc, args, out)
	case "list":
		return userList(e, out)
	case "enable", "disable":
		if len(args) != 1 {
			return fmt.Errorf("用法：frp-auth user %s <用户名>", sub)
		}
		status := model.StatusActive
		if sub == "disable" {
			status = model.StatusDisabled
		}
		id, err := svc.IDByName(args[0])
		if err != nil {
			return err
		}
		if err := svc.SetStatus(id, status); err != nil {
			return err
		}
		fmt.Fprintf(out, "已%s用户 %s（运行中的服务最多 %s 后生效）\n", map[string]string{"enable": "启用", "disable": "禁用"}[sub], args[0], e.cfg.Cache.RefreshInterval)
		return nil
	case "reset-token":
		if len(args) != 1 {
			return errors.New("用法：frp-auth user reset-token <用户名>")
		}
		id, err := svc.IDByName(args[0])
		if err != nil {
			return err
		}
		tok, err := svc.ResetToken(id)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "新 token（只显示这一次，旧配置将失效）：\n%s\n", tok)
		return nil
	case "expire":
		if len(args) != 2 {
			return errors.New("用法：frp-auth user expire <用户名> <YYYY-MM-DD|RFC3339|never>")
		}
		t, err := parseExpire(args[1], e.cfg.Location)
		if err != nil {
			return err
		}
		id, err := svc.IDByName(args[0])
		if err != nil {
			return err
		}
		return svc.SetExpire(id, t)
	case "domain":
		return userDomain(svc, args, out)
	case "config":
		fs := flag.NewFlagSet("config", flag.ContinueOnError)
		examples := fs.String("example", "", "附带示例代理：ssh,rdp,web,nas")
		pos, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New("用法：frp-auth user config <用户名> [--example ssh,web]")
		}
		id, err := svc.IDByName(pos[0])
		if err != nil {
			return err
		}
		b, err := svc.RenderConfig(id, splitCSV(*examples), time.Now())
		if err != nil {
			return err
		}
		_, err = out.Write(b)
		return err
	default:
		return fmt.Errorf("未知子命令 user %s", sub)
	}
}

func userAdd(cfg *config.Config, svc *usersvc.Service, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("user add", flag.ContinueOnError)
	display := fs.String("display", "", "显示名，如 妈妈")
	ports := fs.String("ports", "", "端口段，如 10100-10199；留空自动分配")
	maxProxies := fs.Int("max-proxies", 10, "最大同时在线代理数")
	types := fs.String("types", "", "可用代理类型，逗号分隔，默认 tcp,udp,http")
	bandwidth := fs.String("bandwidth", "", "单代理带宽上限，如 2MB")
	quotaGB := fs.Float64("quota-gb", 0, "每月流量配额（GB），0 表示不限")
	cidrs := fs.String("cidrs", "", "访问者 IP 白名单，逗号分隔 CIDR")
	expire := fs.String("expire", "", "到期日期 YYYY-MM-DD")
	subs := fs.String("subdomain", "", "子域名前缀，逗号分隔")
	customs := fs.String("custom", "", "自定义域名，逗号分隔")
	note := fs.String("note", "", "备注")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("用法：frp-auth user add <用户名> [选项]")
	}
	p := usersvc.CreateParams{
		Params: usersvc.Params{
			DisplayName: *display, MaxProxies: *maxProxies, AllowedTypes: splitCSV(*types),
			BandwidthLimit: *bandwidth, MonthlyQuotaBytes: int64(*quotaGB * (1 << 30)),
			AllowedVisitorCIDRs: splitCSV(*cidrs), Note: *note,
		},
		Username: pos[0], Subdomains: splitCSV(*subs), CustomDomains: splitCSV(*customs),
	}
	if *ports != "" {
		if p.PortMin, p.PortMax, err = config.ParsePortRange(*ports); err != nil {
			return err
		}
	}
	if *expire != "" {
		if p.ExpireAt, err = parseExpire(*expire, cfg.Location); err != nil {
			return err
		}
	}
	u, tok, err := svc.Create(p)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "已创建用户 %s，端口段 %d-%d\ntoken（只显示这一次）：\n%s\n\n生成配置：frp-auth user config %s --example ssh\n",
		u.Username, u.PortMin, u.PortMax, tok, u.Username)
	return nil
}

func userList(e *env, out io.Writer) error {
	users, err := e.store.ListUsers()
	if err != nil {
		return err
	}
	domains, err := e.store.ListAllDomains()
	if err != nil {
		return err
	}
	byUser := map[int64][]string{}
	for _, d := range domains {
		byUser[d.UserID] = append(byUser[d.UserID], d.Value)
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "用户名\t显示名\t状态\t端口段\t类型\t最大代理\t到期\t域名")
	for _, u := range users {
		exp := "永不"
		if u.ExpireAt != nil {
			exp = u.ExpireAt.In(e.cfg.Location).Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d-%d\t%s\t%d\t%s\t%s\n", u.Username, u.DisplayName, u.Status,
			u.PortMin, u.PortMax, strings.Join(u.AllowedTypes, ","), u.MaxProxies, exp, strings.Join(byUser[u.ID], ","))
	}
	return tw.Flush()
}

func userDomain(svc *usersvc.Service, args []string, out io.Writer) error {
	switch {
	case len(args) == 4 && args[0] == "add":
		id, err := svc.IDByName(args[1])
		if err != nil {
			return err
		}
		if _, err := svc.AddDomain(id, args[2], args[3]); err != nil {
			return err
		}
	case len(args) == 3 && args[0] == "rm":
		id, err := svc.IDByName(args[1])
		if err != nil {
			return err
		}
		did, err := svc.DomainIDByValue(id, args[2])
		if err != nil {
			return err
		}
		if err := svc.RemoveDomain(id, did); err != nil {
			return err
		}
	default:
		return errors.New("用法：frp-auth user domain add <用户名> subdomain|custom <值> | rm <用户名> <值>")
	}
	fmt.Fprintln(out, "完成")
	return nil
}

// parseExpire 解析到期时间：YYYY-MM-DD 表示该日 0 点（配置时区）起失效；也接受 RFC3339；never 表示永不过期。
func parseExpire(s string, loc *time.Location) (*time.Time, error) {
	if s == "never" || s == "" {
		return nil, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		return &t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t, nil
	}
	return nil, fmt.Errorf("到期时间格式不正确 %q，应为 YYYY-MM-DD、RFC3339 或 never", s)
}

func cmdProxy(path string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "list" {
		return errors.New("用法：frp-auth proxy list [用户名]")
	}
	e, err := openEnv(path)
	if err != nil {
		return err
	}
	defer e.store.Close()
	var uid int64
	if len(args) > 1 {
		u, err := e.store.GetUserByName(args[1])
		if err != nil {
			return err
		}
		uid = u.ID
	}
	ps, err := e.store.ListProxies(uid)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "名称\t类型\t远程端口\t子域名\t在线")
	for _, p := range ps {
		port := ""
		if p.RemotePort > 0 {
			port = strconv.Itoa(p.RemotePort)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%v\n", p.Name, p.Type, port, p.Subdomain, p.Online)
	}
	return tw.Flush()
}
