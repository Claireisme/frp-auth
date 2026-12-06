// frp-auth：frps 多用户插件 + 管理面板。
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	_ "time/tzdata" // 运行镜像里没有时区数据库时也能识别 timezone
)

// Version 在构建时通过 -ldflags 注入。
var Version = "dev"

const usage = `frp-auth —— frps 多用户插件

用法：
  frp-auth [-c 配置文件] <命令> [参数]

命令：
  serve                               启动服务（插件接口 + 管理面板）
  admin reset-password [管理员名]      重置管理员密码（打印随机密码，登录后须修改）
  user add <用户名> [选项]             创建用户，打印一次性 token
  user list                           列出用户
  user enable|disable <用户名>         启用 / 禁用
  user reset-token <用户名>            重置 token，旧配置立即失效
  user expire <用户名> <日期|never>    设置到期时间（YYYY-MM-DD，当天 0 点起失效）
  user domain add <用户名> subdomain|custom <值>
  user domain rm <用户名> <值>
  user config <用户名> [--example ssh,rdp,web,nas]   输出 frpc.toml
  proxy list [用户名]                  列出代理及在线状态
  backup [-o 文件]                     备份数据库（运行中也可执行）
  restore <备份文件>                   恢复数据库（须先停止服务）
  healthcheck [--frps]                检查服务是否正常（Docker 健康检查用）
  gencert --ip <IP> [--dir 目录]       IP 模式：生成管理面板自签证书并显示指纹
  version                             显示版本

配置文件默认 ./frp-auth.toml，也可用环境变量 FRP_AUTH_CONFIG 指定；
所有配置项都可用 FRP_AUTH_<大写路径> 覆盖，如 FRP_AUTH_SECURITY_SECRET_KEY。
`

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	gfs := flag.NewFlagSet("frp-auth", flag.ContinueOnError)
	gfs.SetOutput(io.Discard)
	cfgPath := gfs.String("c", "", "配置文件路径")
	if err := gfs.Parse(args); err != nil {
		fmt.Fprint(out, usage)
		return err
	}
	rest := gfs.Args()
	if len(rest) == 0 {
		fmt.Fprint(out, usage)
		return errors.New("缺少命令")
	}
	path := resolveConfigPath(*cfgPath)

	switch rest[0] {
	case "version":
		fmt.Fprintln(out, "frp-auth", Version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	case "serve":
		return cmdServe(path)
	case "user":
		return cmdUser(path, rest[1:], out)
	case "admin":
		return cmdAdmin(path, rest[1:], out)
	case "proxy":
		return cmdProxy(path, rest[1:], out)
	case "backup":
		return cmdBackup(path, rest[1:], out)
	case "restore":
		return cmdRestore(path, rest[1:], out)
	case "healthcheck":
		return cmdHealthcheck(path, rest[1:], out)
	case "gencert":
		return cmdGencert(rest[1:], out)
	default:
		fmt.Fprint(out, usage)
		return fmt.Errorf("未知命令 %q", rest[0])
	}
}

// resolveConfigPath：显式参数 > FRP_AUTH_CONFIG > ./frp-auth.toml（不存在时只用环境变量）。
func resolveConfigPath(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if p := os.Getenv("FRP_AUTH_CONFIG"); p != "" {
		return p
	}
	if _, err := os.Stat("frp-auth.toml"); err == nil {
		return "frp-auth.toml"
	}
	return ""
}

// parseInterspersed 允许选项与位置参数混排，返回位置参数。
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
