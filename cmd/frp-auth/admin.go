package main

import (
	"errors"
	"fmt"
	"io"
	"time"

	"frp-auth/internal/auth"
	"frp-auth/internal/model"
	"frp-auth/internal/store"
)

func cmdAdmin(path string, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "reset-password" || len(args) > 2 {
		return errors.New("用法：frp-auth admin reset-password [管理员名]")
	}
	e, err := openEnv(path)
	if err != nil {
		return err
	}
	defer e.store.Close()
	name := ""
	if len(args) == 2 {
		name = args[1]
	}
	pw, err := auth.ResetPassword(e.store, name)
	if errors.Is(err, store.ErrNotFound) {
		if n, _ := e.store.CountAdmins(); n == 0 {
			return errors.New("还没有管理员：请启动服务后用日志中的设置码在网页上完成初始设置")
		}
		return fmt.Errorf("管理员 %q 不存在", name)
	}
	if err != nil {
		return err
	}
	_ = e.store.InsertAudit(model.AuditLog{Time: time.Now(), Actor: "cli", Action: "admin_password_reset", Detail: `{}`})
	fmt.Fprintf(out, "新密码（只显示这一次，登录后须立即修改）：\n%s\n所有已登录的会话已失效。\n", pw)
	return nil
}
