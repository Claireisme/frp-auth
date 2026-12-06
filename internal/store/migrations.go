package store

// migrations 按顺序执行，索引 + 1 即版本号。已发布的迁移不得修改，只能追加。
var migrations = []string{
	// v1：SPEC 第 4 节的全部表
	`
CREATE TABLE admins (
	id                   INTEGER PRIMARY KEY AUTOINCREMENT,
	username             TEXT NOT NULL UNIQUE,
	password_hash        TEXT NOT NULL,
	must_change_password INTEGER NOT NULL DEFAULT 0,
	pwd_version          INTEGER NOT NULL DEFAULT 1,
	created_at           TEXT NOT NULL,
	updated_at           TEXT NOT NULL
);

CREATE TABLE users (
	id                    INTEGER PRIMARY KEY AUTOINCREMENT,
	username              TEXT NOT NULL UNIQUE,
	display_name          TEXT NOT NULL DEFAULT '',
	token_enc             BLOB NOT NULL,
	token_hash            TEXT NOT NULL,
	status                TEXT NOT NULL DEFAULT 'active',
	expire_at             TEXT,
	port_min              INTEGER NOT NULL,
	port_max              INTEGER NOT NULL,
	max_proxies           INTEGER NOT NULL DEFAULT 10,
	allowed_types         TEXT NOT NULL DEFAULT 'tcp,udp,http',
	bandwidth_limit       TEXT NOT NULL DEFAULT '',
	monthly_quota_bytes   INTEGER NOT NULL DEFAULT 0,
	allowed_visitor_cidrs TEXT NOT NULL DEFAULT '',
	note                  TEXT NOT NULL DEFAULT '',
	last_login_at         TEXT,
	last_login_ip         TEXT NOT NULL DEFAULT '',
	created_at            TEXT NOT NULL,
	updated_at            TEXT NOT NULL
);

CREATE TABLE user_domains (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	kind    TEXT NOT NULL,
	value   TEXT NOT NULL UNIQUE
);
CREATE INDEX idx_user_domains_user ON user_domains(user_id);

CREATE TABLE proxies (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id        INTEGER NOT NULL,
	name           TEXT NOT NULL UNIQUE,
	type           TEXT NOT NULL,
	remote_port    INTEGER,
	subdomain      TEXT NOT NULL DEFAULT '',
	custom_domains TEXT NOT NULL DEFAULT '',
	online         INTEGER NOT NULL DEFAULT 0,
	last_start_at  TEXT,
	last_close_at  TEXT
);
CREATE INDEX idx_proxies_user ON proxies(user_id);

CREATE TABLE traffic_daily (
	proxy_name TEXT NOT NULL,
	date       TEXT NOT NULL,
	user_id    INTEGER NOT NULL,
	bytes_in   INTEGER NOT NULL DEFAULT 0,
	bytes_out  INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (proxy_name, date, user_id)
);
CREATE INDEX idx_traffic_user_date ON traffic_daily(user_id, date);

CREATE TABLE traffic_cursor (
	proxy_name TEXT PRIMARY KEY,
	last_in    INTEGER NOT NULL DEFAULT 0,
	last_out   INTEGER NOT NULL DEFAULT 0,
	last_date  TEXT NOT NULL DEFAULT ''
);

CREATE TABLE audit_logs (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	time    TEXT NOT NULL,
	actor   TEXT NOT NULL,
	user_id INTEGER,
	action  TEXT NOT NULL,
	detail  TEXT NOT NULL DEFAULT '{}',
	ip      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_audit_time ON audit_logs(time);
CREATE INDEX idx_audit_user ON audit_logs(user_id, time);

CREATE TABLE install_links (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	code_hash TEXT NOT NULL UNIQUE,
	platform  TEXT NOT NULL,
	expire_at TEXT NOT NULL,
	used_at   TEXT
);
`,
	// v2（M3）：安装链接记录附带的示例代理与创建时间
	`
ALTER TABLE install_links ADD COLUMN examples TEXT NOT NULL DEFAULT '';
ALTER TABLE install_links ADD COLUMN created_at TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_install_links_user ON install_links(user_id);
`,
}
