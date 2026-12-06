package api

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"regexp"
	"strings"
	"time"

	"frp-auth/internal/crypto"
	"frp-auth/internal/installer"
	"frp-auth/internal/model"
	"frp-auth/internal/store"
)

const installLinkTTL = 24 * time.Hour

var installCodeRe = regexp.MustCompile(`^[0-9A-Za-z]{20,64}$`)

type installLinkBody struct {
	Platform string   `json:"platform"`
	Examples []string `json:"examples"`
}

// handleCreateInstallLink：POST /api/users/{id}/install-links，生成一次性安装链接。
// 下载码只在这次响应中出现，数据库只存它的 SHA-256。
func (s *Server) handleCreateInstallLink(w http.ResponseWriter, r *http.Request) {
	u, valid := s.loadUser(w, r)
	if !valid {
		return
	}
	var b installLinkBody
	if err := decode(r, &b); err != nil {
		s.handleErr(w, err)
		return
	}
	if !installer.ValidPlatform(b.Platform) {
		fail(w, http.StatusBadRequest, "platform 只能是 "+strings.Join(installer.Platforms, " / "))
		return
	}
	// 先试渲染一次，提前发现无效的示例名等问题，避免生成一条用不了的链接
	if _, err := s.Users.RenderConfig(u.ID, b.Examples, s.Now()); err != nil {
		s.handleErr(w, err)
		return
	}
	code, err := crypto.RandomCode(18)
	if err != nil {
		s.internalError(w, err)
		return
	}
	now := s.Now()
	exp := now.Add(installLinkTTL)
	if _, err := s.Store.CreateInstallLink(store.InstallLink{UserID: u.ID, Platform: b.Platform,
		Examples: strings.Join(b.Examples, ","), ExpireAt: exp}, crypto.HashToken(code), now); err != nil {
		s.internalError(w, err)
		return
	}
	actor := "admin"
	if a := adminFrom(r); a != nil {
		actor = "admin:" + a.Username
	}
	id := u.ID
	s.Store.InsertAudit(model.AuditLog{Time: now, Actor: actor, UserID: &id, Action: "install_link_create", IP: clientIP(r),
		Detail: fmt.Sprintf(`{"platform":%q}`, b.Platform)})
	resp := map[string]any{
		"code": code, "path": "/i/" + code, "platform": b.Platform,
		"expire_at": exp.UTC().Format(time.RFC3339), "frpc_version": s.Cfg.Install.FrpcVersion,
		"docker_image": s.Cfg.Install.DockerImage,
	}
	// IP 模式：面板是自签证书，安装命令要带上公钥指纹（curl --pinnedpubkey）
	if p := s.Cfg.Pins; p != nil {
		resp["pin"] = p.PubKey
		resp["fingerprint"] = p.Fingerprint()
	}
	ok(w, resp)
}

var installPage = template.Must(template.New("p").Parse(`<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>frpc 安装</title>
<style>body{font-family:-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;max-width:560px;margin:48px auto;padding:0 16px;line-height:1.7;color:#303133}
code{background:#f4f4f5;padding:2px 6px;border-radius:4px}</style></head>
<body><h2>{{.Title}}</h2><p>{{.Msg}}</p></body></html>`))

func installHTML(w http.ResponseWriter, status int, title, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	installPage.Execute(w, map[string]string{"Title": title, "Msg": msg})
}

// handleInstall：GET /i/{code}，凭一次性下载码下发安装内容，无需登录。
// 脚本类平台（Linux / macOS / Docker）被浏览器打开时只显示提示、不消耗链接，
// 避免聊天软件的链接预览或误点把链接用掉。
func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	if !installCodeRe.MatchString(code) {
		installHTML(w, http.StatusNotFound, "链接无效", "请向管理员重新索取安装链接。")
		return
	}
	hash := crypto.HashToken(code)
	now := s.Now()
	l, err := s.Store.PeekInstallLink(hash, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			installHTML(w, http.StatusGone, "链接已失效", "安装链接只能使用一次，且 24 小时内有效。请向管理员重新索取。")
			return
		}
		s.internalError(w, err)
		return
	}
	if installer.IsScript(l.Platform) && strings.Contains(r.Header.Get("User-Agent"), "Mozilla") {
		installHTML(w, http.StatusOK, "请在终端中运行安装命令",
			"这是一个命令行安装链接，请复制管理员发给你的整条命令，粘贴到终端（Linux / macOS）或 NAS 的 SSH 中运行。直接在浏览器打开不会安装，链接仍然有效。")
		return
	}
	l, err = s.Store.ConsumeInstallLink(hash, now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) { // 并发下被别人抢先用掉
			installHTML(w, http.StatusGone, "链接已失效", "安装链接只能使用一次。请向管理员重新索取。")
			return
		}
		s.internalError(w, err)
		return
	}
	u, err := s.Store.GetUser(l.UserID)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	var examples []string
	if l.Examples != "" {
		examples = strings.Split(l.Examples, ",")
	}
	cfg, err := s.Users.RenderConfig(u.ID, examples, now)
	if err != nil {
		s.internalError(w, err)
		return
	}
	params := installer.Params{User: u.Username, Version: s.Cfg.Install.FrpcVersion,
		DownloadBase: s.Cfg.Install.DownloadBase, Config: cfg, Now: now}
	if p := s.Cfg.Pins; p != nil {
		params.PinPubKey, params.PinCertSHA256 = p.PubKey, p.CertSHA256
	}
	out, err := installer.Build(l.Platform, params)
	if err != nil {
		s.internalError(w, err)
		return
	}
	id := u.ID
	s.Store.InsertAudit(model.AuditLog{Time: now, Actor: "install", UserID: &id, Action: "install_link_used", IP: clientIP(r),
		Detail: fmt.Sprintf(`{"platform":%q}`, l.Platform)})
	w.Header().Set("Content-Type", out.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	if out.Filename != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, out.Filename))
	}
	w.Write(out.Body)
}
